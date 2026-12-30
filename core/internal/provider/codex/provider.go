// Package codex runs durable, application-configured Codex turns over the app-server protocol.
package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

var (
	ErrWorkerLost    = fmt.Errorf("codex: worker lost, reopen the provider and reconcile interrupted work: %w", provider.ErrWorkerLost)
	ErrSessionLost   = provider.ErrSessionLost
	ErrConfigChanged = provider.ErrConfigChanged
	ErrProtocol      = fmt.Errorf("codex: unexpected app-server response: %w", provider.ErrProtocol)
	ErrClosed        = provider.ErrClosed
	ErrIsolation     = fmt.Errorf("codex: execution profile or thread policy mismatch: %w", provider.ErrIsolation)
)

// Options binds this instance to one trusted profile. AccountID is an
// application label. Home is always a dedicated SDK directory.
type Options struct {
	Runtime provider.RuntimeOptions
	provider.Profile
	BinaryPath string // Defaults to codex from PATH.
	// SignInFlow selects managed sign-in for NewAuthenticator only.
	// Leave empty for SignInBrowser or choose SignInDeviceCode.
	SignInFlow provider.SignInFlow
	// IdleTimeout stops the app-server after this much inactivity. Zero defaults to five minutes.
	IdleTimeout time.Duration
	// MaxIdleThreads limits warm conversations. Zero defaults to 16.
	MaxIdleThreads int
}

type session struct {
	srv     *server
	id      string
	turnID  string
	total   *counts
	discard bool
}

type Provider struct {
	managed                *lifecycle.Sessions
	account, modelProvider string
	binary                 string
	device                 bool
	args                   []string
	profile                *profile
	runtime                *lifecycle.Manager
	mu                     sync.Mutex
	srv                    *server
	sessions               map[string]*session // idle threads only
	inUse                  int
	transition             chan struct{}
	timer                  *time.Timer
	idleTimeout            time.Duration
	maxIdle                int
	discarded              int // unsubscribed threads may still be loaded by Codex
}

var _ provider.Subscription = (*Provider)(nil)
var _ provider.RestoreProvider = (*Provider)(nil)

// New starts one app-server and verifies a ChatGPT login. Call Close when done.
func New(ctx context.Context, opts Options) (*Provider, error) {
	return open(ctx, opts, "openai")
}

func open(ctx context.Context, opts Options, backend string, args ...string) (*Provider, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p, err := setupProvider(ctx, opts, backend, args...)
	if err != nil {
		return nil, err
	}
	profile := p.profile
	p.srv, err = p.launch(ctx)
	if err != nil {
		profile.lock.Close()
		return nil, err
	}
	p.runtime = lifecycle.New(opts.Runtime, p.closeWorker)
	p.managed = lifecycle.NewSessions(p.runtime, p, filepath.Dir(profile.index), p.account, p.validateConfig, p.nativeStatus)
	p.mu.Lock()
	p.armTimer()
	p.mu.Unlock()
	return p, nil
}

func setupProvider(ctx context.Context, opts Options, backend string, args ...string) (*Provider, error) {
	if err := lifecycle.Validate(opts.Runtime); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.MaxIdleThreads < 0 || opts.IdleTimeout < 0 {
		return nil, fmt.Errorf("%w: negative Codex idle limit", provider.ErrInvalidRequest)
	}
	if err := opts.Profile.Validate(); err != nil {
		return nil, err
	}
	info, err := os.Stat(opts.Home)
	if err != nil || !info.IsDir() {
		return nil, errors.New("codex: missing profile directory")
	}
	binary, err := exec.LookPath(cmp.Or(opts.BinaryPath, "codex"))
	if err != nil {
		return nil, err
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return nil, err
	}
	if err := checkVersion(ctx, binary); err != nil {
		return nil, err
	}
	owner := backend
	device := opts.Mode == provider.ProfileDevice
	if device {
		if backend != "openai" {
			return nil, ErrIsolation
		}
		owner = "openai/device"
	}
	profile, err := acquire(opts.Home, opts.AccountID, owner)
	if err != nil {
		return nil, err
	}
	p := &Provider{
		device: device, modelProvider: backend, profile: profile, account: opts.AccountID, binary: binary, args: append([]string(nil), args...),
		idleTimeout: cmp.Or(opts.IdleTimeout, 5*time.Minute), maxIdle: cmp.Or(opts.MaxIdleThreads, 16),
		sessions: make(map[string]*session),
	}
	return p, nil
}

func (p *Provider) launch(ctx context.Context) (*server, error) {
	s, err := p.startServer(ctx)
	if err != nil {
		return nil, err
	}
	if p.device {
		err = p.attachDevice(ctx, s)
	}
	if err == nil {
		_, _, err = p.nativeIdentity(ctx, s)
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (p *Provider) startServer(ctx context.Context) (*server, error) {
	profile := p.profile
	if err := profile.verify(); err != nil {
		return nil, err
	}
	cfg := serverConfig{home: profile.home, work: profile.work}
	if p.device {
		cfg.refresh = p.refreshDevice
	}
	s, err := start(ctx, p.binary, cfg, p.args...)
	if err != nil {
		return nil, err
	}
	if err == nil {
		err = profile.checkEffective(ctx, s)
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (p *Provider) Stats() provider.RuntimeStats {
	stats := p.runtime.Stats()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.srv != nil && !p.srv.exited() {
		stats.IdleSessions = len(p.sessions)
	}
	return stats
}

func (p *Provider) Shutdown(ctx context.Context) error { return p.runtime.Shutdown(ctx) }

func (p *Provider) Close() error { return p.runtime.Close() }

func (p *Provider) SessionStatus(ctx context.Context, id string) (provider.SessionStatus, error) {
	return p.runtime.Status(ctx, id, p.nativeStatus)
}

func (p *Provider) nativeStatus(id string) (provider.SessionStatus, error) {
	b := p.profile.lookup(digest([]byte(id)))
	if b.Thread == "" && !b.Pending {
		return provider.SessionStatus{}, provider.ErrSessionNotFound
	}
	return b.Status(id, b.Model), nil
}

func (p *Provider) validateConfig(r provider.Request) error {
	if r.Settings.Persistent && r.Model != "gpt-6.3-astra" {
		return provider.ErrUnsupported
	}
	_, err := p.threadParams(r)
	return err
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (p *Provider) threadParams(r provider.Request) (obj, error) {
	if r.AccountID != p.account || r.SessionID == "" || strings.TrimSpace(r.Model) == "" {
		return nil, fmt.Errorf("codex: invalid account, session or model: %w", provider.ErrInvalidRequest)
	}
	if r.Compaction.ClaudeAutoCompactWindow != 0 || r.Compaction.CodexAutoCompactAt < 0 {
		return nil, provider.ErrInvalidRequest
	}
	if !supported(r.Model) {
		return nil, ErrUnknownModel
	}
	tools := make([]obj, 0, len(r.Tools))
	for _, t := range r.Tools {
		if !toolName.MatchString(t.Name) {
			return nil, fmt.Errorf("codex: invalid tool name: %w", provider.ErrInvalidRequest)
		}
		tools = append(tools, obj{"type": "function", "name": t.Name, "inputSchema": t.InputSchema, "description": t.Description, "deferLoading": false})
	}
	cfg := threadConfig(r.Compaction.CodexAutoCompactAt)
	if r.ConfigRevision != 0 {
		cfg["model_catalog_json"] = p.profile.sessionCatalog
		if r.Settings.Verbosity != "" {
			cfg["model_verbosity"] = r.Settings.Verbosity
		}
	}
	return obj{
		"model": r.Model, "modelProvider": p.modelProvider, "allowProviderModelFallback": false, "ephemeral": false, "dynamicTools": tools,
		"baseInstructions": r.Instructions, "developerInstructions": "", "config": cfg,
		"environments": []any{}, "approvalPolicy": "never", "sandbox": "read-only", "cwd": p.profile.work,
	}, nil
}

func threadConfig(limit int64) obj {
	config := obj{"web_search": "disabled"}
	if limit > 0 {
		config["model_auto_compact_token_limit"] = limit
	}
	return config
}

func (p *Provider) target() turn.Target {
	return turn.Target{Adapter: "codex", Profile: p.profile.home, Account: p.account, Native: func(items []provider.Item) ([]byte, error) {
		wire, err := encodeHistory(items)
		if err != nil {
			return nil, provider.ErrInvalidHistory
		}
		return json.Marshal(wire)
	}}
}

func (p *Provider) PrepareHandoff(r provider.Request, h provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if _, err := p.threadParams(r); err != nil {
		return nil, err
	}
	return p.target().Prepare(r, h, opts)
}

func (p *Provider) PrepareReturn(ctx context.Context, r provider.Request, h provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if _, err := p.threadParams(r); err != nil {
		return nil, err
	}
	return p.target().Return(ctx, p, r, h, opts)
}

// Run resumes completed turns by application session ID, including after a
// worker restart. No uncertain turn is resubmitted. Reconcile interrupted work
// before using Rollback or Restore. Keep the same model, instructions and tools on resume.
func (p *Provider) Run(ctx context.Context, r provider.Request, h provider.Handlers) (provider.Result, error) {
	var result provider.Result
	if r.Handoff != nil {
		if err := p.target().Check(r); err != nil {
			return result, err
		}
	}
	bridge, err := turn.New(r, h)
	if err != nil {
		return result, err
	}
	err = p.withSession(ctx, r, bridge, func(ctx context.Context, s *session, pending *binding) (provider.Result, error) {
		// The pending first-run marker covers injection and turn/start together.
		// An interrupted import is discarded by first-turn rollback.
		if r.Handoff != nil && r.Handoff.Preview() != "" {
			if err := s.inject(ctx, json.RawMessage(r.Handoff.Preview())); err != nil {
				return provider.Result{}, err
			}
			if err := ctx.Err(); err != nil {
				return provider.Result{}, err
			}
		}
		res, err := p.runTurn(ctx, s, r, pending, bridge)
		if err != nil {
			return provider.Result{}, err
		}
		res.ConfigRevision, res.Settings = r.ConfigRevision, r.Settings
		result, err = bridge.Finish(ctx, res)
		return result, err
	})
	if err != nil {
		return provider.Result{}, err
	}
	return result, nil
}

func (p *Provider) withSession(ctx context.Context, r provider.Request, bridge *turn.Bridge, fn func(context.Context, *session, *binding) (provider.Result, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	params, err := p.threadParams(r)
	if err != nil {
		return err
	}
	config, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ctx, release, err := p.runtime.Begin(ctx, r, bridge)
	if err != nil {
		return err
	}
	defer release()
	restore := bridge == nil
	key := digest([]byte(r.SessionID))
	saved := p.profile.lookup(key)
	p.runtime.Previous(r.SessionID, saved.LastCommitted, saved.LastCompaction)
	fingerprint := digest(config)
	attachment := ""
	if r.ConfigRevision != 0 {
		if restore {
			return provider.ErrInvalidRequest
		}
		attachment = fingerprint
		fingerprint, err = turn.Configuration(r)
		if err != nil {
			return err
		}
	}
	switch {
	case saved.Compaction != nil:
		return ErrSessionLost
	case restore && saved.Thread != "" && !saved.Pending:
		return errors.New("codex: cannot restore over a completed thread")
	case saved.Pending && !restore:
		return ErrSessionLost
	case !restore && saved.Thread != "" && saved.Config != fingerprint:
		return ErrConfigChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := turn.CheckHead(r.Handoff, saved.Thread != "", saved.LastCommitted); err != nil {
		return err
	}
	s, err := p.checkout(ctx, key)
	if err != nil {
		return err
	}
	defer p.checkin(key, s)
	if err := p.checkExecution(ctx, s.srv); err != nil {
		return err
	}
	// Recheck on this exact server before forking, injecting history or
	// arming a pending marker. Model availability can change between runs.
	if r.ConfigRevision != 0 {
		ms, err := listModels(ctx, s.srv)
		if err != nil {
			return err
		}
		if err = validateSelection(ms, r.Model, r.Settings); err != nil {
			return err
		}
	}
	// Warm resumes can ignore thread overrides. Stage changes on a
	// verified fork and preserve the source until the run commits.
	returning := saved.Thread != "" && ((r.Handoff != nil && r.Handoff.Preview() != "") || saved.Attachment != attachment)
	if returning {
		// Injected items are outside native turn boundaries. Fork first so
		// rollback can always return to a thread free of the missed suffix.
		if err := s.srv.verifyTail(ctx, saved.Thread, saved.LastTurn); err != nil {
			return err
		}
		if s.id != "" {
			s.srv.cleanup("thread/unsubscribe", s.id, "")
			s.id = ""
		}
		s.discard = true
		if err := p.forkConfigured(ctx, s, saved, params); err != nil {
			return err
		}
		s.total = saved.Usage
	} else if s.id == "" {
		if restore {
			saved = binding{}
		}
		if err := p.attach(ctx, s, r.Model, params, saved); err != nil {
			if errors.Is(err, ErrSessionLost) {
				saved.Pending = true
				return errors.Join(err, p.profile.record(key, saved))
			}
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		// A delayed thread/start acknowledgment arrived after cancellation.
		// Drop any new, uncommitted thread without replacing the checkpoint.
		if restore || saved.Thread == "" {
			s.discard = true
		}
		return err
	}
	// Restore builds a separate thread. Keep the original binding intact
	// until injection succeeds. Only a Run can produce a commit receipt.
	next := binding{Attachment: attachment, Thread: s.id, Config: fingerprint, Model: r.Model, AutoCompactAt: r.Compaction.CodexAutoCompactAt}
	if !restore {
		if returning {
			next.ReturnSource = saved.Thread
		}
		next.Record = saved.Record
		next.Usage = saved.Usage
		next.LastTurn = saved.LastTurn
		next.FirstRun = saved.Thread == ""
		next.BeginRequest(r, bridge.RunID(), bridge.StartedAt(), checkpoint.UUID())
		if err = p.profile.record(key, next); err != nil {
			s.discard = true
			return err
		}
	}
	answer, err := fn(ctx, s, &next)
	if err == nil {
		if !restore {
			next.ReturnSource = ""
			next.FirstRun = false
			next.Commit(answer)
			next.LastCommitted.History = bridge.Anchor(r, saved.Thread == "", saved.LastCommitted)
			next.Usage = s.total
			next.LastTurn = s.turnID
		}
		err = p.profile.record(key, next)
	}
	if err != nil && !restore && !errors.Is(err, ErrSessionLost) {
		err = errors.Join(err, ErrSessionLost)
	}
	if err != nil {
		s.discard = true
	}
	return err
}

type threadResponse struct {
	Model, ModelProvider, Cwd, ApprovalPolicy string
	Sandbox                                   struct {
		Type          string
		NetworkAccess bool
	}
	InstructionSources []string
	Thread             struct {
		ID, ForkedFromID string
		Ephemeral        *bool
	}
}

func (p *Provider) validThread(t threadResponse, model string) bool {
	return t.Thread.Ephemeral != nil && !*t.Thread.Ephemeral && t.Model == model && t.Thread.ID != "" &&
		t.ModelProvider == p.modelProvider && t.Sandbox.Type == "readOnly" && !t.Sandbox.NetworkAccess &&
		t.ApprovalPolicy == "never" && t.Cwd == p.profile.work && len(t.InstructionSources) == 0
}

// Apply after fingerprinting so pre-7C requests keep their original digest.
// Both catalogs are SDK-generated and verified before each attachment.
func (p *Provider) restrict(params obj) {
	cfg := params["config"].(obj)
	if cfg["model_catalog_json"] != p.profile.sessionCatalog {
		cfg["model_catalog_json"] = p.profile.catalog
	}
}

func (p *Provider) attach(ctx context.Context, s *session, model string, params obj, saved binding) error {
	p.restrict(params)
	method := "thread/start"
	if saved.Thread != "" {
		method = "thread/resume"
		params["threadId"] = saved.Thread
		params["excludeTurns"] = true
		// The stored thread owns its dynamic tools. Its exact startup request
		// was fingerprinted before the first turn.
		for _, key := range []string{"dynamicTools", "ephemeral", "allowProviderModelFallback"} {
			delete(params, key)
		}
	}
	var t threadResponse
	if err := s.srv.call(ctx, method, params, &t); err != nil {
		if saved.Thread != "" && ctx.Err() == nil && !errors.Is(err, ErrWorkerLost) {
			return fmt.Errorf("%w: %w", ErrSessionLost, err)
		}
		return err
	}
	if !p.validThread(t, model) || (saved.Thread != "" && saved.Thread != t.Thread.ID) {
		s.srv.cleanup("thread/unsubscribe", t.Thread.ID, "")
		return fmt.Errorf("%w: %s", ErrIsolation, method)
	}
	s.id, s.total = t.Thread.ID, saved.Usage
	return nil
}

func (srv *server) cleanup(method, thread, turnID string) {
	if thread == "" {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	params := obj{"threadId": thread}
	if turnID != "" {
		params["turnId"] = turnID
	}
	_ = srv.call(ctx, method, params, nil)
}

// CreateSession saves a new configuration. The first Run opens native history.
func (p *Provider) CreateSession(ctx context.Context, config provider.SessionConfig) (provider.Session, error) {
	return p.managed.CreateSession(ctx, config)
}

// OpenSession returns a handle to a previously created SDK-managed session.
func (p *Provider) OpenSession(ctx context.Context, id string) (provider.Session, error) {
	return p.managed.OpenSession(ctx, id)
}
