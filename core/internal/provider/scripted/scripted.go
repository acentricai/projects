// Package scripted is a provider without a model. The test, or the script of
// core-dev, plays the model: it speaks, calls tools and decides when a turn ends.
package scripted

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// Model is the only model it offers.
const Model = "scripted"

// Provider keeps sessions in memory, optionally backed by a profile.
type Provider struct {
	play     func(*Turn)
	mu       sync.Mutex
	sessions map[string]*session
	running  sync.WaitGroup
	active   int
	closed   bool
	account  string
	home     string
}

// New returns a provider that calls play in a goroutine of its own for every
// turn. A test usually passes the turn on through a channel.
func New(play func(*Turn)) *Provider {
	return &Provider{play: play, sessions: map[string]*session{}, account: "scripted"}
}

// Open makes it the runtime of an account, as accounts.Factory expects. The
// sessions stay when it is closed, so it can be opened again.
func (p *Provider) Open(_ context.Context, profile provider.Profile) (provider.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.account, p.closed = profile.AccountID, false
	return p, nil
}

func (p *Provider) CreateSession(_ context.Context, c provider.SessionConfig) (provider.Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.ID == "" || c.Model != Model || c.Settings.Validate() != nil {
		return nil, provider.ErrInvalidRequest
	}
	if _, err := p.find(c.ID); err == nil {
		return nil, provider.ErrSessionExists
	} else if !errors.Is(err, provider.ErrSessionNotFound) {
		return nil, err
	}
	c.Revision, c.Settings = 1, cleared(c.Settings)
	s := &session{p: p, config: c, status: provider.SessionStatus{SessionID: c.ID, State: provider.SessionIdle, Model: c.Model}}
	if err := s.save(); err != nil {
		return nil, err
	}
	p.sessions[c.ID] = s
	return s, nil
}

func (p *Provider) OpenSession(_ context.Context, id string) (provider.Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.find(id)
}

func (p *Provider) Account(context.Context) (provider.Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return provider.Account{ID: p.account, Provider: "scripted"}, nil
}

func (*Provider) Models(context.Context) (provider.Catalog, error) {
	levels := []provider.Reasoning{provider.ReasoningLow, provider.ReasoningHigh}
	return provider.Catalog{{Provider: "scripted", ID: Model, Name: "Scripted", IsDefault: true, Capabilities: provider.ModelCapabilities{
		Reasoning: provider.ReasoningCapabilities{Supported: new(true), Levels: levels, Default: provider.ReasoningLow},
	}}}, nil
}

func (p *Provider) ValidateSettings(ctx context.Context, model string, x provider.Settings) error {
	catalog, _ := p.Models(ctx)
	m, ok := catalog.Find(model)
	if !ok {
		return provider.ErrModel
	}
	return m.ValidateSettings(x)
}

func (p *Provider) Limits(context.Context) (provider.Limits, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return provider.Limits{AccountID: p.account, Provider: "scripted", CheckedAt: time.Now(), Unavailable: provider.LimitsUnsupported}, nil
}

func (p *Provider) Stats() provider.RuntimeStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return provider.RuntimeStats{ActiveRuns: p.active, ShuttingDown: p.closed}
}

func (p *Provider) enter(by int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if by > 0 && p.closed {
		return provider.ErrClosed
	}
	p.active += by
	p.running.Add(by)
	return nil
}

func (p *Provider) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	done := make(chan struct{})
	go func() { p.running.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		p.cancel()
		return ctx.Err()
	}
}

func (p *Provider) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cancel()
	p.running.Wait()
	return nil
}

func (p *Provider) cancel() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.sessions {
		s.mu.Lock()
		if s.stop != nil {
			s.stop()
		}
		s.mu.Unlock()
	}
}

type session struct {
	p        *Provider
	mu       sync.Mutex
	config   provider.SessionConfig
	status   provider.SessionStatus
	turn     *Turn
	stop     context.CancelFunc
	report   provider.RecoveryReport // Of the interrupted turn.
	active   *provider.InterruptedRun
	writeErr error               // A failed save invalidates this handle until the profile reopens.
	pending  bool                // A steer waits to be recorded.
	known    []string            // The runs in the conversation. Empty if some of them were left out.
	planned  map[string][]string // By the digest of a handoff.
}

func (s *session) Config(context.Context) (provider.SessionConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		return provider.SessionConfig{}, s.writeErr
	}
	return s.config, nil
}

func (s *session) update(change func(*provider.SessionConfig)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.config
	change(&next)
	if err := next.Settings.Validate(); err != nil {
		return err
	}
	next.Settings = cleared(next.Settings)
	next.Revision++
	s.config = next
	return s.save()
}

// cleared stores a default as the absence of a choice, like the real adapters.
func cleared(x provider.Settings) provider.Settings {
	if x.Reasoning == provider.ReasoningDefault {
		x.Reasoning = ""
	}
	if x.Verbosity == provider.VerbosityDefault {
		x.Verbosity = ""
	}
	return x
}

func (s *session) UpdateInstructions(_ context.Context, text string) error {
	return s.update(func(c *provider.SessionConfig) { c.Instructions = text })
}

func (s *session) UpdateCompaction(_ context.Context, x provider.CompactionSettings) error {
	return s.update(func(c *provider.SessionConfig) { c.Compaction = x })
}

func (s *session) UpdateSettings(_ context.Context, x provider.SettingsPatch) error {
	return s.update(func(c *provider.SessionConfig) {
		if x.Reasoning != "" {
			c.Settings.Reasoning, c.Settings.Persistent = x.Reasoning, false
		}
		if x.Persistent != nil {
			c.Settings.Persistent = *x.Persistent
			if *x.Persistent && x.Reasoning == "" {
				c.Settings.Reasoning = ""
			}
		}
		if x.Verbosity != "" {
			c.Settings.Verbosity = x.Verbosity
		}
	})
}

func (s *session) Status(context.Context) (provider.SessionStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		return provider.SessionStatus{}, s.writeErr
	}
	return s.status, nil
}

func (s *session) InspectRecovery(context.Context) (provider.RecoveryReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.Interrupted == nil {
		return provider.RecoveryReport{}, provider.ErrNoRecoveryRequired
	}
	return s.report, nil
}

func (s *session) Adopt(_ context.Context, a provider.Adoption) (provider.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.status.Interrupted == nil:
		return provider.Result{}, provider.ErrNoRecoveryRequired
	case !s.report.CanAdopt || !a.Reconciled || a.FinalSequence == 0:
		return provider.Result{}, provider.ErrCannotAdopt
	case a.RunID != s.report.RunID || a.EvidenceID != s.report.EvidenceID:
		return provider.Result{}, provider.ErrRecoveryChanged
	}
	run := s.status.Interrupted
	s.status.LastCommitted = &provider.RunCheckpoint{ConfigRevision: run.ConfigRevision, Settings: run.Settings, RunID: a.RunID, FinalSequence: a.FinalSequence, Adopted: true, Steers: s.report.Steers, CompletedAt: time.Now()}
	s.known = nil // As with a real adapter, only its own commits prove the history.
	if err := s.settle(); err != nil {
		return provider.Result{}, err
	}
	return provider.Result{RunID: a.RunID, FinalSequence: a.FinalSequence}, nil
}

func (s *session) Rollback(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.Interrupted == nil {
		return provider.ErrNoRecoveryRequired
	}
	return s.settle()
}

func (s *session) settle() error {
	s.status.State, s.status.Interrupted, s.report = provider.SessionIdle, nil, provider.RecoveryReport{}
	return s.save()
}

func (s *session) Steer(_ context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	receipt := provider.SteerReceipt{MessageID: r.MessageID, AttemptID: r.Run.AttemptID, State: provider.SteerUnsent}
	if s.status.RunRef == nil || r.Run != *s.status.RunRef {
		return receipt, provider.ErrStaleRun
	}
	if s.pending {
		return receipt, provider.ErrSteerBusy
	}
	s.pending = true
	s.turn.Steers <- r
	receipt.State = provider.SteerPending
	return receipt, nil
}

func (s *session) Run(ctx context.Context, r provider.RunRequest, h provider.Handlers) (result provider.Result, err error) {
	if err := s.p.enter(1); err != nil {
		return provider.Result{}, err
	}
	defer s.p.enter(-1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	if s.writeErr != nil {
		err := s.writeErr
		s.mu.Unlock()
		return provider.Result{}, err
	}
	switch s.status.State {
	case provider.SessionRunning:
		s.mu.Unlock()
		return provider.Result{}, provider.ErrSessionBusy
	case provider.SessionRecoveryRequired:
		s.mu.Unlock()
		return provider.Result{}, provider.ErrSessionLost
	}
	known, err := s.learn(r)
	if err != nil {
		s.mu.Unlock()
		return provider.Result{}, err
	}
	config := s.config
	ref := provider.RunRef{SessionID: config.ID, RunID: r.RunID, AttemptID: rand.Text()}
	t := &Turn{Request: r, Config: config, Steers: make(chan provider.SteerRequest, 1), ctx: ctx, steps: make(chan func(*play) error), ended: make(chan struct{})}
	s.turn, s.stop, s.pending = t, cancel, false
	s.status.State, s.status.RunID, s.status.RunRef, s.status.StartedAt = provider.SessionRunning, r.RunID, &ref, time.Now()
	s.active = &provider.InterruptedRun{ConfigRevision: config.Revision, Settings: config.Settings, RunID: r.RunID, StartedAt: s.status.StartedAt}
	if err := s.save(); err != nil {
		s.turn, s.stop, s.active = nil, nil, nil
		s.status.State, s.status.RunID, s.status.RunRef, s.status.StartedAt = provider.SessionIdle, "", nil, time.Time{}
		s.mu.Unlock()
		return provider.Result{}, err
	}
	s.mu.Unlock()

	p := &play{session: s, ctx: ctx, handlers: h, run: r.RunID, report: provider.RecoveryReport{
		RunID: r.RunID, Ended: true, NativeState: provider.NativeRunInterrupted, CanRollback: true, Items: []provider.Item{r.UserMessage()}}}
	defer func() {
		defer close(t.ended)
		s.mu.Lock()
		defer s.mu.Unlock()

		s.turn, s.stop = nil, nil
		s.status.RunID, s.status.RunRef, s.status.StartedAt = "", nil, time.Time{}
		if err == nil {
			// A message that came too late for the turn. As with the real providers, the
			// checkpoint says that the model did not get it, so it can go into the next one.
			select {
			case r := <-t.Steers:
				p.report.Steers = append(p.report.Steers, provider.SteerReceipt{AttemptID: r.Run.AttemptID, MessageID: r.MessageID, State: provider.SteerRejected})
			default:
			}
			s.status.State, s.known = provider.SessionIdle, known
			s.status.LastCommitted = &provider.RunCheckpoint{ConfigRevision: config.Revision, Settings: config.Settings, Steers: p.report.Steers, RunID: r.RunID, FinalSequence: p.sequence, CompletedAt: time.Now(), Usage: t.Usage}
		} else {
			s.status.State = provider.SessionRecoveryRequired
			s.status.Interrupted = s.active
			s.report = p.report
		}
		s.active = nil
		if saveErr := s.save(); saveErr != nil {
			result = provider.Result{}
			err = errors.Join(err, saveErr, provider.ErrSessionLost)
		}
	}()
	go s.p.play(t)
	for {
		select {
		case <-ctx.Done():
			return provider.Result{}, errors.Join(ctx.Err(), provider.ErrSessionLost)
		case step := <-t.steps:
			if err := step(p); err != nil {
				return provider.Result{}, errors.Join(err, provider.ErrSessionLost)
			}
			if p.done {
				return provider.Result{ConfigRevision: config.Revision, Settings: config.Settings, RunID: r.RunID, FinalSequence: p.sequence, Text: p.text, Usage: t.Usage}, nil
			}
		}
	}
}

// Turn is one run, seen from the model. Each method returns when the runtime has
// handled the step, or does nothing if the run is over.
type Turn struct {
	Request provider.RunRequest
	Config  provider.SessionConfig
	Steers  chan provider.SteerRequest // Accepted, not yet recorded.
	Usage   *provider.Usage            // Reported when the turn commits. Set it before Finish.

	ctx   context.Context
	steps chan func(*play) error
	ended chan struct{}
}

// Done closes when the run is over, for example because it was cancelled.
func (t *Turn) Done() <-chan struct{} { return t.ended }

func (t *Turn) step(f func(*play) error) {
	handled := make(chan struct{})
	select {
	case t.steps <- func(p *play) error { defer close(handled); return f(p) }:
		<-handled
	case <-t.ended:
	}
}

// Say adds a message and continues.
func (t *Turn) Say(text string) {
	t.step(func(p *play) error { return p.emit(provider.AssistantMessage{Text: text}) })
}

// Finish says the last message and commits the turn.
func (t *Turn) Finish(text string) {
	t.step(func(p *play) error {
		if err := p.emit(provider.AssistantMessage{Text: text}); err != nil {
			return err
		}
		p.text, p.done = text, true
		return nil
	})
	<-t.ended
}

// Lose ends the run with an error. Recovery will report the state. Completed
// means that the model finished with the text, but the commit was lost.
func (t *Turn) Lose(state provider.NativeRunState, text string) {
	t.step(func(p *play) error {
		p.report.NativeState = state
		if state == provider.NativeRunUnknown {
			// A missing native transcript cannot identify a run or prove rollback safe.
			p.report = provider.RecoveryReport{Ended: true, NativeState: state, ItemsPartial: true}
		}
		if state == provider.NativeRunCompleted {
			p.report.Items = append(p.report.Items, provider.AssistantMessage{Text: text})
			p.report.CanAdopt, p.report.EvidenceID = true, "evidence-"+p.run
		}
		return errors.New("scripted: connection lost")
	})
	<-t.ended
}

// Compact summarizes the conversation so far. Done is what the provider reports in
// the end, completed or skipped.
func (t *Turn) Compact(done provider.CompactionStage) {
	t.step(func(p *play) error {
		if p.handlers.OnCompaction == nil {
			return nil
		}
		for _, stage := range []provider.CompactionStage{provider.CompactionStarted, done} {
			if err := p.handlers.OnCompaction(p.ctx, provider.CompactionUpdate{Stage: stage}); err != nil {
				return err
			}
		}
		return nil
	})
}

// Call calls tools that overlap, and returns their results in the same order.
// Live events group the calls together. Recovery pairs each call with its
// result instead, as Codex does when reading native history.
func (t *Turn) Call(calls ...provider.ToolCall) (results []provider.ToolResult) {
	t.step(func(p *play) error {
		for i := range calls {
			if len(calls[i].Arguments) == 0 {
				calls[i].Arguments = json.RawMessage("{}")
			}
			if err := p.emit(calls[i]); err != nil {
				return err
			}
		}
		results = make([]provider.ToolResult, len(calls))
		errs := make([]error, len(calls))
		var wg sync.WaitGroup
		for i, c := range calls {
			wg.Go(func() { results[i], errs[i] = p.handlers.OnToolCall(p.ctx, c) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
		for i, c := range calls {
			r := results[i]
			finished := provider.ToolFinished{CallID: c.ID, ImageDigest: provider.DigestImages(r.Images), Result: provider.ToolResult{Text: r.Text, IsError: r.IsError}}
			if err := p.emit(finished); err != nil {
				return err
			}
		}
		if n := len(calls); n > 1 {
			group := p.report.Items[len(p.report.Items)-2*n:]
			finished := slices.Clone(group[n:])
			for i, call := range calls {
				group[2*i], group[2*i+1] = call, finished[i]
			}
		}
		return nil
	})
	return results
}

// Record confirms that a steer became part of the conversation.
func (t *Turn) Record(r provider.SteerRequest) {
	t.step(func(p *play) error {
		p.report.Steers = append(p.report.Steers, provider.SteerReceipt{AttemptID: r.Run.AttemptID, MessageID: r.MessageID, State: provider.SteerRecorded})
		p.session.mu.Lock()
		p.session.pending = false
		p.session.mu.Unlock()
		return p.emit(provider.SteerMessage{MessageID: r.MessageID, Text: r.Text, ImageDigest: provider.DigestImages(r.Images)})
	})
}

// play is the runtime's side of a run. Only the goroutine of Run uses it.
type play struct {
	session  *session
	ctx      context.Context
	handlers provider.Handlers
	run      string
	sequence uint64
	text     string
	done     bool
	report   provider.RecoveryReport
}

func (p *play) emit(item provider.Item) error {
	p.report.Items = append(slices.Clip(p.report.Items), item)
	p.sequence++
	if p.handlers.OnEvent == nil {
		return nil
	}
	return p.handlers.OnEvent(p.ctx, provider.Event{RunID: p.run, Sequence: p.sequence, Item: item})
}
