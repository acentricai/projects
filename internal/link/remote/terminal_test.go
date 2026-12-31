//go:build darwin || linux

package remote

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

// screen is a terminal without output that writes down its input and sizes.
type screen struct {
	mu     sync.Mutex
	got    []string
	stuck  bool // Takes no input.
	closed chan struct{}
}

func (h *screen) add(s string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s[0] != '[' && len(h.got) > 0 && h.got[len(h.got)-1][0] != '[' {
		h.got[len(h.got)-1] += s
		return
	}
	h.got = append(h.got, s)
}

func (h *screen) Write(p []byte) (int, error) {
	if h.stuck {
		<-h.closed
		return 0, m.ErrDetached
	}
	h.add(string(p))
	return len(p), nil
}
func (h *screen) Resize(_ context.Context, s m.TerminalSize) error {
	h.add(fmt.Sprintf("[%dx%d]", s.Cols, s.Rows))
	return nil
}
func (h *screen) Info() m.TerminalInfo {
	return m.TerminalInfo{ID: "one", Size: m.TerminalSize{Cols: 80, Rows: 24}}
}
func (h *screen) Read([]byte) (int, error)          { <-h.closed; return 0, m.ErrDetached }
func (h *screen) Wait(context.Context) (int, error) { <-h.closed; return 0, m.ErrDetached }
func (h *screen) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.closed:
	default:
		close(h.closed)
	}
	return nil
}

type screenHost struct {
	*fakeHost
	screen *screen
}

func (h screenHost) AttachTerminal(context.Context, m.TerminalID) (m.Terminal, error) {
	return h.screen, nil
}

// Input and sizes arrive in their order, also the last ones before Close, and also at a
// Host that speaks version 1 of the protocol.
func TestTerminalInput(t *testing.T) {
	for _, direct := range []bool{true, false} {
		h := screenHost{host(t), &screen{closed: make(chan struct{})}}
		c := connect(t, h)
		term, err := c.AttachTerminal(t.Context(), "one")
		check(t, err)
		if !term.(*terminal).direct {
			t.Fatal("the Host does not take input directly")
		}
		term.(*terminal).direct = direct
		paste := strings.Repeat("p", 3*chunkSize+1)
		for _, key := range "hello" {
			_, err := term.Write([]byte(string(key)))
			check(t, err)
		}
		check(t, term.Resize(t.Context(), m.TerminalSize{Cols: 100, Rows: 30}))
		n, err := io.WriteString(term, paste)
		if err != nil || n != len(paste) {
			t.Fatal(n, err)
		}
		expect(t, term.Resize(t.Context(), m.TerminalSize{}), m.ErrInvalid)
		check(t, term.Close())
		<-h.screen.closed
		if !slices.Equal(h.screen.got, []string{"hello", "[100x30]", paste}) {
			t.Fatalf("direct %v: %.60q", direct, h.screen.got)
		}
		_, err = term.Write([]byte("late"))
		expect(t, err, m.ErrDetached)
		expect(t, term.Resize(t.Context(), m.TerminalSize{Cols: 1, Rows: 1}), m.ErrDetached)
	}
}

// A program that reads nothing keeps nobody from leaving.
func TestCloseStuckTerminal(t *testing.T) {
	h := screenHost{host(t), &screen{stuck: true, closed: make(chan struct{})}}
	term, err := connect(t, h).AttachTerminal(t.Context(), "one")
	check(t, err)
	_, err = term.Write([]byte("nobody reads this"))
	check(t, err)
	begin := time.Now()
	check(t, term.Close())
	if took := time.Since(begin); took > 2*closeLimit {
		t.Fatal(took)
	}
	select {
	case <-h.screen.closed:
	case <-time.After(4 * time.Second):
		t.Fatal("still attached")
	}
}
