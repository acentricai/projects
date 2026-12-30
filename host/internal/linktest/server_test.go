//go:build darwin || linux

package linktest

import (
	"context"
	"hash/crc32"
	"io"
	"math/rand"
	"strings"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/remote"
)

func TestResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	d := host(t)
	c := connect(t, d)
	dir := t.TempDir()
	cmd, err := c.Bash(ctx, "printf start; until test -e resume; do sleep 0.05; done; printf finish", m.RunOptions{ID: "job", Cwd: dir, Timeout: 12 * time.Second})
	check(t, err)
	defer d.StopCommand(context.Background(), cmd.ID)
	log, err := c.OpenOutput(ctx, cmd.ID, m.OutputOptions{Follow: true})
	check(t, err)
	defer log.Close()
	readExact(t, log, "start")
	term, err := c.OpenTerminal(ctx, m.TerminalOptions{Command: "printf hello; read line"})
	check(t, err)
	readExact(t, term, "hello")
	id := term.Info().ID
	check(t, c.Close())
	if c.Info().Online || c.Info().ID != d.Info().ID {
		t.Fatal(c.Info())
	}
	_, err = c.WaitCommand(ctx, cmd.ID, 0)
	expect(t, err, m.ErrOffline)
	_, err = io.ReadAll(log)
	expect(t, err, m.ErrOffline)
	_, err = term.Wait(ctx)
	expect(t, err, m.ErrOffline)

	next := connect(t, d)
	reattached, err := next.AttachTerminal(ctx, id)
	check(t, err)
	defer reattached.Close()
	readExact(t, reattached, "hello")
	check(t, reattached.Close())
	check(t, next.CloseTerminal(ctx, id))
	_, err = next.AttachTerminal(ctx, id)
	expect(t, err, m.ErrNotFound)
	check(t, put(ctx, next, dir+"/resume", strings.NewReader("")))
	out, err := next.OpenOutput(ctx, cmd.ID, m.OutputOptions{Follow: true, Offset: 5})
	check(t, err)
	if got := string(readAll(t, out)); got != "finish" {
		t.Fatal(got)
	}
	result, err := next.WaitCommand(ctx, cmd.ID, time.Second)
	check(t, err)
	if result.State != m.Exited || string(result.Result.Tail) != "startfinish" {
		t.Fatal(result)
	}
}

func TestCancelIndependentOperations(t *testing.T) {
	ctx := t.Context()
	d := host(t)
	c := connect(t, d)
	cmd, err := c.Bash(ctx, "printf ok; exec sleep 20", m.RunOptions{ID: "slow", Timeout: 15 * time.Second})
	check(t, err)
	defer d.StopCommand(context.Background(), cmd.ID)
	follow, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := c.OpenOutput(follow, cmd.ID, m.OutputOptions{Follow: true})
	check(t, err)
	defer r.Close()
	readExact(t, r, "ok")
	result := make(chan error, 1)
	go func() { _, err := io.ReadAll(r); result <- err }()
	wait, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	_, err = c.WaitCommand(wait, cmd.ID, time.Minute)
	expect(t, err, context.DeadlineExceeded)
	cancel()
	select {
	case err := <-result:
		expect(t, err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("log read did not unblock")
	}
	current, err := c.WaitCommand(ctx, cmd.ID, 0)
	check(t, err)
	if current.State.Done() {
		t.Fatal("cancellation killed process")
	}
	for range 2 {
		check(t, c.StopCommand(ctx, cmd.ID))
	}
	current, err = c.WaitCommand(ctx, cmd.ID, 5*time.Second)
	check(t, err)
	if current.State != m.Stopped || current.Result.StoppedBy != m.StopRequested {
		t.Fatal(current)
	}
}

func TestBlockedTerminal(t *testing.T) {
	ctx := t.Context()
	c := connect(t, host(t))
	a, err := c.OpenTerminal(ctx, m.TerminalOptions{Command: "stty raw -echo; printf ready; exec sleep 20"})
	check(t, err)
	defer a.Close()
	readExact(t, a, "ready")
	results := make(chan error, 2)
	go func() { _, err := a.Read(make([]byte, 1)); results <- err }()
	go func() { _, err := a.Write(make([]byte, 1<<20)); results <- err }()
	select {
	case err := <-results:
		t.Fatal("expected blocked I/O", err)
	case <-time.After(100 * time.Millisecond):
	}
	check(t, a.Close())
	for range 2 {
		select {
		case err := <-results:
			expect(t, err, m.ErrDetached)
		case <-time.After(3 * time.Second):
			t.Fatal("blocked terminal")
		}
	}
	check(t, c.CloseTerminal(ctx, a.Info().ID))
}

// Keep one download stalled beyond the stream window while a second
// operation transfers a file larger than a protocol value.
func TestConcurrentTransfers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c := connect(t, host(t))
	path := t.TempDir() + "/large"
	const size = (32 << 20) + 777
	source := io.LimitReader(rand.New(rand.NewSource(7)), size)
	sent, received := crc32.NewIEEE(), crc32.NewIEEE()
	check(t, put(ctx, c, path, io.TeeReader(source, sent)))
	stalled, err := c.OpenFile(ctx, path, 0)
	check(t, err)
	defer stalled.Close()
	_, err = io.ReadFull(stalled, make([]byte, 1))
	check(t, err)
	r, err := c.OpenFile(ctx, path, 0)
	check(t, err)
	defer r.Close()
	n, err := io.Copy(received, r)
	check(t, err)
	if n != size || sent.Sum32() != received.Sum32() {
		t.Fatal("corrupt large transfer", n)
	}
	check(t, stalled.Close())
	_, err = stalled.Read(make([]byte, 1))
	expect(t, err, io.ErrClosedPipe)
}

type cancelReader struct{ cancel context.CancelFunc }

func (src cancelReader) Read(p []byte) (int, error) {
	src.cancel()
	return copy(p, "discard"), nil
}

func TestFileCancellation(t *testing.T) {
	c := connect(t, host(t))
	path := t.TempDir() + "/canceled"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	expect(t, put(ctx, c, path, cancelReader{cancel}), context.Canceled)
	// A canceled write creates nothing.
	_, err := c.Stat(t.Context(), path)
	expect(t, err, m.ErrNotFound)
}

func TestServeShutdown(t *testing.T) {
	d := host(t)
	client, server := sessions(t, d)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- remote.Serve(ctx, server, d) }()
	c, err := remote.NewClient(ctx, client)
	check(t, err)
	// Leave an incomplete request and a live PTY open while remote.Serve exits.
	st, err := client.OpenStream(ctx)
	check(t, err)
	_, err = st.Write([]byte{1}) // value frame without length
	check(t, err)
	term, err := c.OpenTerminal(ctx, m.TerminalOptions{Command: "printf ready; read x"})
	check(t, err)
	readExact(t, term, "ready")
	cancel()
	select {
	case err := <-done:
		expect(t, err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("remote.Serve blocked on active streams")
	}
	<-c.Done()
	list, err := d.ListTerminals(t.Context())
	check(t, err)
	if len(list) != 1 || list[0].Attached {
		t.Fatal(list)
	}
}

func TestDisconnectDuringReplacement(t *testing.T) {
	d := host(t)
	path := t.TempDir() + "/original"
	check(t, put(t.Context(), d, path, strings.NewReader("original")))
	// The first part exceeds the stream window, so the Host has read some
	// file data before the disconnect. Wait for Serve to exit before inspecting it.
	t.Run("interrupt", func(t *testing.T) {
		c := connect(t, d)
		src := io.MultiReader(strings.NewReader(strings.Repeat("a", 1<<20)), cancelReader{func() { check(t, c.Close()) }})
		expect(t, put(t.Context(), c, path, src), m.ErrOffline)
	})
	next := connect(t, d)
	r, err := next.OpenFile(t.Context(), path, 0)
	check(t, err)
	if string(readAll(t, r)) != "original" {
		t.Fatal("interrupted upload changed destination")
	}
}
