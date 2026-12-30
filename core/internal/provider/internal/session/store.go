// Package session owns durable checkpoints for providers that resume a
// native transcript by ID and can fork at a specific assistant message.
package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/recovery"
	"github.com/acentricai/projects/core/internal/provider/internal/steering"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

type Store struct {
	dir, account, owner string
	identity            func(context.Context) (string, error)
	*lifecycle.Manager
}

func Open(ctx context.Context, home, account string, opts provider.RuntimeOptions, identity func(context.Context) (string, error)) (*Store, error) {
	unlock, err := Lock(home)
	if err != nil {
		return nil, err
	}
	p := &Store{dir: Dir(home), account: account, identity: identity}
	if p.owner, err = identity(ctx); err == nil {
		err = BindOwner(home, p.owner)
	}
	if err != nil {
		return nil, errors.Join(err, unlock())
	}
	p.Manager = lifecycle.New(opts, unlock)
	return p, nil
}

// Dir is where an adapter keeps its own files in a profile. The native program
// runs in the empty directory Work.
func Dir(home string) string  { return filepath.Join(home, ".core") }
func Work(home string) string { return filepath.Join(Dir(home), "work") }

// Lock makes sure that one runtime or sign-in uses the profile at a time.
func Lock(home string) (unlock func() error, err error) {
	if err := os.MkdirAll(Work(home), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(Dir(home), "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = provider.ErrProfileBusy
		}
		return nil, err
	}
	return f.Close, nil
}

// BindOwner remembers whose login the profile holds, and refuses another one: it
// could not read the sessions.
func BindOwner(home, owner string) error {
	path := filepath.Join(Dir(home), "owner")
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return checkpoint.WriteBytes(path, []byte(owner))
	case err == nil && string(b) != owner:
		return provider.ErrLogin
	}
	return err
}

func Digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func (p *Store) CheckOwner(owner string) error {
	if p.owner != owner {
		return provider.ErrLogin
	}
	return nil
}

type Checkpoint struct {
	Session, Last string
	Totals        *provider.Usage `json:",omitempty"` // cumulative native accounting at this position
}

// textHandoff identifies the exact native prompt without storing its text.
// The original application input starts at Offset bytes in the message.
type textHandoff struct {
	Version      int
	Offset       int
	PromptDigest string
}

type binding struct {
	Handoff *textHandoff `json:",omitempty"`
	Checkpoint
	Config string
	Model  string `json:",omitempty"`
	checkpoint.Record
}

// Begin saves the native identity before a prompt can reach the provider.
type Begin struct {
	Start  func(nativeSession, promptID string) error
	Enable func(context.Context, steering.Send) *steering.Attempt
}

// Run marks the session uncertain before inference. Only a fully acknowledged
// turn followed by a successful atomic save clears that marker.
func (p *Store) Run(ctx context.Context, r adapter.Request, bridge *turn.Bridge, fn func(context.Context, Checkpoint, *Begin) (Checkpoint, provider.Result, error)) (provider.Result, error) {
	var result provider.Result
	err := p.withSession(ctx, r, bridge, func(ctx context.Context, path string, b binding) error {
		if b.Pending {
			return provider.ErrSessionLost
		}
		if err := turn.CheckHead(r.Handoff, b.Config != "", b.LastCommitted); err != nil {
			return err
		}
		fresh := b.Config == ""
		hash, err := turn.Configuration(r)
		if err != nil {
			return err
		}
		if b.Config != "" && b.Config != hash {
			return provider.ErrConfigChanged
		}
		b.Config, b.Model = hash, r.Model
		// Permit provider setup and model validation before arming the
		// marker. Invalid selections and signed-out profiles can retry.
		begin := func(native, prompt string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if b.Pending || native == "" || (b.Session != "" && native != b.Session) {
				return provider.ErrIsolation
			}
			marker := b
			marker.Session = native
			if r.Handoff != nil && r.Handoff.Preview() != "" {
				marker.Handoff = &textHandoff{Version: 1, Offset: len(r.Handoff.Preview()), PromptDigest: Digest(Prompt(r))}
			}
			marker.BeginRequest(r, bridge.RunID(), bridge.StartedAt(), prompt)
			marker.PromptLayout = PromptLayout(r)
			err := checkpoint.Write(path, marker)
			if err == nil || errors.Is(err, provider.ErrSessionLost) {
				// Rename succeeded, even if syncing the directory failed.
				b = marker
			}
			return err
		}
		var attempt *steering.Attempt
		var disable func()
		enable := func(run context.Context, send steering.Send) *steering.Attempt {
			ref := provider.RunRef{SessionID: r.SessionID, RunID: bridge.RunID(), AttemptID: checkpoint.UUID()}
			attempt = steering.New(run, ref, func(log []checkpoint.SteerIntent) error {
				marker := b
				marker.SteerLog = log
				if err := checkpoint.Write(path, marker); err != nil {
					return err
				}
				b.SteerLog = log
				return nil
			}, send)
			disable = p.EnableSteering(ref, attempt)
			return attempt
		}
		next, answer, err := fn(ctx, b.Checkpoint, &Begin{Start: begin, Enable: enable})
		if attempt != nil {
			disable()
			if closeErr := attempt.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
		if err != nil {
			if b.Pending && !errors.Is(err, provider.ErrSessionLost) {
				return errors.Join(err, provider.ErrSessionLost)
			}
			if !b.Pending && errors.Is(err, provider.ErrSessionLost) {
				// Resume validation failed before any prompt was dispatched.
				b.Pending = true
				if e := checkpoint.Write(path, b); e != nil {
					return errors.Join(err, e)
				}
			}
			return err
		}
		if !b.Pending || next.Session == "" || next.Last == "" || (b.Session != "" && b.Session != next.Session) {
			return provider.ErrSessionLost
		}
		b.Checkpoint = next
		b.Handoff = nil
		anchor := bridge.Anchor(r, fresh, b.LastCommitted)
		answer = b.Commit(answer)
		b.LastCommitted.History = anchor
		if err := checkpoint.Write(path, b); err != nil {
			return errors.Join(err, provider.ErrSessionLost)
		}
		result = answer
		return nil
	})
	return result, err
}

func (p *Store) Rollback(ctx context.Context, session string, fork func(context.Context, Checkpoint) (Checkpoint, error)) error {
	return p.withSession(ctx, adapter.Request{AccountID: p.account, SessionID: session}, nil, func(ctx context.Context, path string, b binding) error {
		if !b.Pending {
			return provider.ErrNoRecoveryRequired
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.Last == "" {
			return checkpoint.Remove(path)
		}

		next, err := fork(ctx, b.Checkpoint)
		if err != nil {
			return err
		}
		if next.Session == "" || next.Last == "" || next.Session == b.Session {
			return provider.ErrSessionLost
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		b.Checkpoint = next
		b.Handoff = nil
		b.ClearPending()
		return checkpoint.Write(path, b)
	})
}

func (p *Store) withSession(ctx context.Context, r adapter.Request, bridge *turn.Bridge, fn func(context.Context, string, binding) error) error {
	if r.AccountID != p.account || r.SessionID == "" {
		return fmt.Errorf("%w: wrong account or empty session", provider.ErrInvalidRequest)
	}
	ctx, release, err := p.Begin(ctx, r, bridge)
	if err != nil {
		return err
	}
	defer release()
	owner, err := p.identity(ctx)
	if err != nil {
		return err
	}
	if owner != p.owner {
		return provider.ErrLogin
	}
	path := p.path(r.SessionID)
	b, err := load(path)
	if err != nil {
		return err
	}
	p.Previous(r.SessionID, b.LastCommitted)
	return fn(ctx, path, b)
}

func (p *Store) path(id string) string { return filepath.Join(p.dir, Digest(id)+".json") }

func load(path string) (binding, error) {
	var b binding
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	if checkpoint.Decode(path, data, &b) != nil || b.Config == "" || !b.Valid() {
		return binding{}, provider.ErrSessionLost
	}
	if h := b.Handoff; h != nil && (b.Interrupted == nil || h.Version != 1 || h.Offset <= 0 || len(h.PromptDigest) != 64) {
		return binding{}, provider.ErrSessionLost
	}
	// The first turn has a native session ID but no committed assistant message
	// to fork from yet.
	if b.Last == "" {
		if !b.Pending || b.LastCommitted != nil || b.Session == "" || b.Interrupted == nil {
			return binding{}, provider.ErrSessionLost
		}
	} else if b.Session == "" {
		return binding{}, provider.ErrSessionLost
	}
	return b, nil
}

func (p *Store) SessionStatus(ctx context.Context, id string) (provider.SessionStatus, error) {
	return p.Status(ctx, id, p.nativeStatus)
}
func (p *Store) Sessions(a adapter.Adapter, validate func(adapter.Request) error) *lifecycle.Sessions {
	return lifecycle.NewSessions(p.Manager, a, p.dir, p.account, validate, p.nativeStatus)
}
func (p *Store) nativeStatus(id string) (provider.SessionStatus, error) {
	b, err := load(p.path(id))
	if err != nil {
		return provider.SessionStatus{}, err
	}
	if b.Config == "" {
		return provider.SessionStatus{}, provider.ErrSessionNotFound
	}
	return b.Status(id, b.Model), nil
}

// ReadHistory returns a verified native assistant ID only for an adoptable tail.
type ReadHistory func(context.Context, Checkpoint, checkpoint.Record, *provider.RecoveryReport) (string, error)

func (b binding) inspect(ctx context.Context, read ReadHistory) (provider.RecoveryReport, string, error) {
	report := recovery.New(b.Record)
	report.Ended = true // Each turn has a process of its own, and Run waits for its end.
	if !b.Pending {
		return report, "", provider.ErrNoRecoveryRequired
	}
	report.CanRollback = b.Last == ""
	if b.Session == "" || read == nil {
		return report, "", nil
	}
	last, err := read(ctx, b.Checkpoint, b.Record, &report)
	if err != nil {
		return report, "", err
	}
	if h := b.Handoff; h != nil && len(report.Items) > 0 {
		user, ok := report.Items[0].(provider.UserMessage)
		if !ok || len(user.Text) <= h.Offset || Digest(user.Text) != h.PromptDigest {
			// Unverified text may contain historical data. Do not publish it
			// as a new prompt or authorize adoption of the wrong attempt.
			canRollback := report.CanRollback
			report = recovery.New(b.Record)
			report.CanRollback, report.Ended = canRollback, true
			return report, "", ctx.Err()
		}
		user.Text = user.Text[h.Offset:]
		report.Items[0] = user
	}
	recovery.Identify(&report, b.Record, b.Session, last)
	return report, last, ctx.Err()
}

// Inspect holds the same session reservation as Rollback. It never publishes a binding.
func (p *Store) Inspect(ctx context.Context, id string, read ReadHistory) (provider.RecoveryReport, error) {
	var report provider.RecoveryReport
	err := p.withSession(ctx, adapter.Request{AccountID: p.account, SessionID: id}, nil, func(ctx context.Context, _ string, b binding) error {
		var err error
		report, _, err = b.inspect(ctx, read)
		return err
	})
	if err != nil {
		return provider.RecoveryReport{}, err
	}
	return report, nil
}

func (p *Store) Adopt(ctx context.Context, id string, ack provider.Adoption, read ReadHistory) (provider.Result, error) {
	var result provider.Result
	err := p.withSession(ctx, adapter.Request{AccountID: p.account, SessionID: id}, nil, func(ctx context.Context, path string, b binding) error {
		report, last, err := b.inspect(ctx, read)
		if err != nil {
			return err
		}
		result, err = recovery.Acknowledge(report, ack)
		if err != nil {
			return err
		}
		b.Last = last
		b.Totals = nil
		b.Handoff = nil
		for i, receipt := range report.Steers {
			b.SteerLog[i].Receipt = receipt
		}
		result = b.Record.Adopt(result)
		if err := ctx.Err(); err != nil {
			return err
		}
		return checkpoint.Write(path, b)
	})
	if err != nil {
		return provider.Result{}, err
	}
	return result, nil
}

// Prompt renders the single user message used by the text adapters.
func PromptLayout(r adapter.Request) provider.InputLayout {
	layout := append(provider.InputLayout(nil), r.Layout...)
	if len(layout) > 0 && r.Handoff != nil {
		layout[0].TextBytes += len(r.Handoff.Preview())
	}
	return layout
}

func Prompt(r adapter.Request) string {
	if r.Handoff != nil {
		return r.Handoff.Preview() + r.Input
	}
	return r.Input
}

func (p *Store) Target(adapter string) turn.Target {
	return turn.Target{Adapter: adapter, Profile: p.dir, Account: p.account}
}
