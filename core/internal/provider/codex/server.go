package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/worker"
)

type obj = map[string]any

type packet struct {
	ID             json.RawMessage
	Method         string
	Params, Result json.RawMessage
	Error          *struct {
		Code    int
		Message string
	}
}

// Keep the reader independent of callbacks and of every other conversation.
// Replies to client RPCs and incoming tool requests use separate ID spaces.
type server struct {
	login    chan packet
	refresh  chan packet
	cmd      *exec.Cmd
	shutdown func()
	writes   chan []byte
	done     chan struct{}
	stopped  chan struct{}
	mu       sync.Mutex
	next     int
	pending  map[int]chan packet
	streams  map[string]chan packet
}

type serverConfig struct {
	home, work string
	authOnly   bool                                       // the device CLI reads its own native credential store
	refresh    func(context.Context, string) (obj, error) // isolated external-token worker only
}

func start(ctx context.Context, binary string, cfg serverConfig, extra ...string) (*server, error) {
	dir, err := os.MkdirTemp("", "provider-codex-*")
	if err != nil {
		return nil, err
	}
	args := []string{"app-server", "--stdio", "--log-dir", filepath.Join(dir, "logs"), "--disable", "hooks", "-c", `web_search="disabled"`}
	codexHome := cfg.home
	switch {
	case cfg.authOnly:
		codexHome = filepath.Join(cfg.home, ".codex")
	case cfg.refresh != nil:
		args = append(args, "-c", `cli_auth_credentials_store="ephemeral"`)
	default:
		args = append(args, "-c", `cli_auth_credentials_store="file"`)
	}
	cmd := exec.Command(binary, append(args, extra...)...)
	cmd.Dir = cfg.work
	cmd.Env = []string{"HOME=" + cfg.home, "USERPROFILE=" + cfg.home, "CODEX_HOME=" + codexHome}
	for _, k := range []string{"PATH", "TMPDIR", "LANG", "USER", "LOGNAME", "SYSTEMROOT", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v := os.Getenv(k); v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	in, out, err := worker.Start(cmd)
	if err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("codex: start: %w", err)
	}
	s := &server{cmd: cmd, login: make(chan packet, 8), writes: make(chan []byte), done: make(chan struct{}), stopped: make(chan struct{}), pending: map[int]chan packet{}, streams: map[string]chan packet{}}
	s.shutdown = sync.OnceFunc(func() {
		in.Close()
		select {
		case <-s.stopped:
		case <-time.After(2 * time.Second):
			cmd.Process.Kill()
			out.Close()
			<-s.stopped
		}
	})
	var ioWG sync.WaitGroup
	if cfg.refresh != nil {
		s.refresh = make(chan packet, 8)
		life, cancel := context.WithCancel(context.Background())
		ioWG.Go(func() { <-s.done; cancel() })
		ioWG.Go(func() { s.refreshLoop(life, cfg.refresh) })
	}
	ioWG.Go(func() { s.writeLoop(in) })
	// Reap the server even if a child inherited the protocol pipe.
	ioWG.Go(func() { _ = in.Wait() })
	go func() {
		defer close(s.stopped)
		defer out.Close()
		scan := bufio.NewScanner(out)
		scan.Buffer(nil, 32<<20)
		for scan.Scan() {
			var p packet
			if json.Unmarshal(scan.Bytes(), &p) != nil || !s.route(p) {
				break
			}
		}
		close(s.done)
		s.cmd.Process.Kill()
		ioWG.Wait()
		os.RemoveAll(dir)
	}()
	if err = s.call(ctx, "initialize", obj{"clientInfo": obj{"name": "provider_sdk", "title": "provider-sdk", "version": "0.1.0"}, "capabilities": obj{"experimentalApi": true}}, nil); err == nil {
		err = s.write(ctx, obj{"method": "initialized"})
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *server) writeLoop(in io.WriteCloser) {
	defer in.Close()
	for {
		select {
		case <-s.done:
			return
		case b := <-s.writes:
			// A wedged server must not indefinitely block Close or other threads.
			timer := time.AfterFunc(10*time.Second, func() { s.cmd.Process.Kill() })
			_, err := in.Write(b)
			timer.Stop()
			if err != nil {
				s.cmd.Process.Kill()
				return
			}
		}
	}
}

// Fail closed on unexpected approval requests, invalid packets or a stalled
// consumer. Dropping an item would corrupt the application transcript.
func (s *server) route(p packet) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var dest chan packet
	if p.Method == "" {
		var id int
		if json.Unmarshal(p.ID, &id) != nil {
			return false
		}
		dest = s.pending[id]
	} else {
		if p.Method == "account/chatgptAuthTokens/refresh" && len(p.ID) > 0 {
			select {
			case s.refresh <- p:
				return true
			default:
				return false
			}
		}
		if len(p.ID) > 0 && p.Method != "item/tool/call" {
			return false
		}
		if p.Method == "account/login/completed" {
			select {
			case s.login <- p:
				return true
			default:
				return false
			}
		}
		switch p.Method {
		case "thread/settings/updated", "item/tool/call", "item/started", "item/completed", "turn/started", "thread/tokenUsage/updated", "turn/completed", "thread/closed":
		default:
			return true
		}
		var key struct{ ThreadID string }
		if json.Unmarshal(p.Params, &key) != nil || key.ThreadID == "" {
			return false
		}
		dest = s.streams[key.ThreadID]
	}
	if dest == nil {
		return true
	} // Late notification or canceled request.
	select {
	case dest <- p:
		return true
	default:
		return false
	}
}

func (s *server) write(ctx context.Context, msg obj) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	select {
	case s.writes <- append(b, '\n'):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrWorkerLost
	}
}

func (s *server) call(ctx context.Context, method string, params obj, out any) error {
	reply := make(chan packet, 1)
	s.mu.Lock()
	s.next++
	id := s.next
	s.pending[id] = reply
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.pending, id); s.mu.Unlock() }()
	if err := s.write(ctx, obj{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		// Once started, a turn needs its ID for interruption. Give the local
		// startup acknowledgment a bounded grace period before retiring it.
		if method == "turn/start" || method == "thread/start" || method == "thread/resume" || method == "thread/fork" {
			select {
			case p := <-reply:
				if p.Error == nil && json.Unmarshal(p.Result, out) == nil {
					return nil
				}
			case <-s.done:
			case <-time.After(2 * time.Second):
			}
		}
		return ctx.Err()
	case <-s.done:
		return ErrWorkerLost
	case p := <-reply:
		// Raw errors may contain credentials or application data.
		if p.Error != nil {
			if method == "account/login/start" {
				return fmt.Errorf("%w: codex login (RPC %d)", provider.ErrAuth, p.Error.Code)
			}
			if method == "account/rateLimits/read" {
				if p.Error.Code == -32601 {
					return provider.ErrUnsupported
				}
				return fmt.Errorf("%w: codex RPC %d", provider.ErrLimitsUnavailable, p.Error.Code)
			}
			if method == "turn/steer" && (p.Error.Code == -32600 || p.Error.Code == -32602) {
				return provider.ErrSteerRejected
			}
			// Only this specific response from the pinned app-server means
			// a cold thread has no readable history.
			if method == "thread/turns/list" && p.Error.Code == -32600 &&
				p.Error.Message == "thread not loaded: "+fmt.Sprint(params["threadId"]) {
				return ErrSessionLost
			}
			return fmt.Errorf("codex: %s failed (RPC %d)", method, p.Error.Code)
		}
		if len(p.Result) == 0 || (out != nil && json.Unmarshal(p.Result, out) != nil) {
			return ErrProtocol
		}
		return nil
	}
}

func (s *server) subscribe(id string) (<-chan packet, func()) {
	events := make(chan packet, 256)
	s.mu.Lock()
	s.streams[id] = events
	s.mu.Unlock()
	return events, func() { s.mu.Lock(); delete(s.streams, id); s.mu.Unlock() }
}

func (s *server) close() {
	s.shutdown()
}
