package loop

import (
	"context"
	"embed"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

//go:embed schema
var files embed.FS

var Schema = store.Schema{Module: "loop", Files: files}

// Accounts lends the provider of an account. *accounts.Service implements it.
type Accounts interface {
	WithSelection(context.Context, accounts.Owner, accounts.Choice, accounts.Grants, func(context.Context, accounts.Sessions) error) error
	WithRecovery(ctx context.Context, account id.Account, session string, use func(context.Context, accounts.Repair) error) error
	WithEnded(ctx context.Context, account id.Account, session string, use func(context.Context) error) error
	PreviewLimits(ctx context.Context, account id.Account, g accounts.Grants, model string) (accounts.Limits, error)
}

// Tools is what the agents can do.
type Tools interface {
	Definitions(team.Subject) []provider.Tool
	// Call runs one tool call. It is called at most once for each run and call ID.
	// Closing release ends the wait for a result, not the work itself.
	Call(ctx context.Context, at Attempt, c provider.ToolCall, release <-chan struct{}) (provider.ToolResult, error)
	// Evidence says what is known about a call whose result was lost. It only
	// looks and never acts. Finding nothing does not prove that nothing happened.
	Evidence(ctx context.Context, at Attempt, c provider.ToolCall) (Evidence, error)
	// SaveTranscript replaces the file at ArchivePath on the Machine of the agent.
	// Whatever happens, that is the old file, no file or all that write writes.
	SaveTranscript(ctx context.Context, who team.Subject, write func(io.Writer) error) error
}

// Attempt is the turn that a tool call belongs to. Its run and the ID of the call
// together identify the call for ever.
type Attempt struct {
	team.Subject
	Run id.Run
}

// Evidence is written for the model. Empty means that nothing was found.
type Evidence string

var (
	// ErrConflict means that the transcript and an event or checkpoint disagree.
	ErrConflict = errors.New("conflicting transcript operation")
	// ErrUnsettled means that nobody knows yet how a turn ended.
	ErrUnsettled = errors.New("a turn is not settled")

	errChanged = errors.New("the agent changed before the turn was sent") // Look again.
	errImages  = errors.New("the stored images of an input are not the ones that arrived")
	errTools   = errors.New("the session has other tools")
)

type Service struct {
	// Environment is an optional local read for the turn environment. Set before Run.
	Environment func(*store.Tx, team.Subject) (bool, []team.PlaceSummary, error)
	// ToldHuman says when an agent last sent the person a message, or zero. Without it,
	// no agent is reminded of a reply. Set before Run.
	ToldHuman func(*store.Tx, team.Subject) (time.Time, error)
	// Background says when the latest background command began whose result the agent
	// still gets, or zero. Set it together with ToldHuman.
	Background func(*store.Tx, id.Agent) (time.Time, error)

	db       *store.DB
	log      *events.Log
	accounts Accounts
	tools    Tools
	changed  chan struct{}
	archives chan struct{} // An archive is due.
	look     time.Duration // So often it looks at the clock while something is due later. Timers stand still while the computer sleeps.

	mu         sync.Mutex // Only for the fields below. Never held while anything else happens.
	slots      map[id.Agent]*slot
	ended      map[id.Agent]ended
	archivists map[id.Agent]chan struct{} // Who writes the archive of an agent. Closed when done.
	exports    map[*team.Subject]struct{} // See CheckExports.
}

// ended is the last turn of an agent that was settled, and the phase it was in then.
// A transaction that began before still sees the turn as unsettled when its slot is
// already gone.
type ended struct {
	run   id.Run
	phase Phase
	since time.Time
}

// slot reserves an agent for one goroutine, from the decision to run or repair it
// until the last callback has returned.
type slot struct {
	wake chan struct{}

	// Guarded by Service.mu.
	run     id.Run // Set before the turn is stored, so that a cancel cannot miss it.
	stop    context.CancelFunc
	phase   Phase
	since   time.Time
	project id.Project // Whose screens show this. Empty if none do, and until it is known.
	member  id.Member
}

// New also marks the turns that the last process was running as uncertain. Run
// looks at them.
func New(ctx context.Context, db *store.DB, log *events.Log, a Accounts) (*Service, error) {
	s := &Service{db: db, log: log, accounts: a, changed: make(chan struct{}, 1), slots: map[id.Agent]*slot{}, ended: map[id.Agent]ended{},
		archives: make(chan struct{}, 1), look: 30 * time.Second, archivists: map[id.Agent]chan struct{}{}, exports: map[*team.Subject]struct{}{}}
	return s, db.Write(ctx, func(tx *store.Tx) error {
		left, err := runs(tx.Query(`SELECT run FROM turns WHERE state IN ('active', 'uncertain') AND state='active'`))
		if err != nil {
			return err
		}
		for _, run := range left {
			t, err := readTurn(tx, run)
			if err != nil {
				return err
			}
			if err := s.uncertain(tx, t); err != nil {
				return err
			}
		}
		return nil
	})
}

// signal makes the dispatcher look again. Signals before it looks count as one.
func (s *Service) signal() { pulse(s.changed) }

func pulse(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Interrupt cancels exactly these turns after the commit. A turn that has ended
// meanwhile, and the next one of its agent, are not affected.
func (s *Service) Interrupt(tx *store.Tx, runs []id.Run) error {
	if len(runs) == 0 {
		return nil
	}
	runs = slices.Clone(runs)
	tx.AfterCommit(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, slot := range s.slots {
			if slot.stop != nil && slices.Contains(runs, slot.run) {
				slot.stop()
			}
		}
	})
	return nil
}
