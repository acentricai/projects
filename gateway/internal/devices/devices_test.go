package devices

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/gateway/internal/state"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string) (*Devices, func()) {
	t.Helper()
	check(t, os.Chmod(dir, 0700))
	s, err := state.Open(dir)
	check(t, err)
	return New(s.DB), func() { check(t, s.Close()) }
}

func pair(t *testing.T, d *Devices, issuer string) (Device, string) {
	t.Helper()
	key, err := d.NewKey(issuer)
	check(t, err)
	v, token, err := d.Pair(key.Key, "Laptop")
	check(t, err)
	return v, token
}

func signedIn(t *testing.T, d *Devices, token string, want bool) {
	t.Helper()
	s, err := d.Enter(t.Context(), token)
	if err == nil {
		s.Leave()
	} else if !errors.Is(err, ErrSignedOut) {
		t.Fatal(err)
	}
	if want != (err == nil) {
		t.Fatalf("signed in: %v", err)
	}
}

func TestOneRedemption(t *testing.T) {
	d, end := open(t, t.TempDir())
	defer end()
	key, err := d.NewKey("")
	check(t, err)
	result := make(chan error, 8)
	for range cap(result) {
		go func() { _, _, err := d.Pair(key.Key, "Phone"); result <- err }()
	}
	paired := 0
	for range cap(result) {
		if err := <-result; err == nil {
			paired++
		} else if !errors.Is(err, ErrInvalidKey) {
			t.Fatal(err)
		}
	}
	if paired != 1 {
		t.Fatalf("one key paired %d browsers", paired)
	}
}

func TestExpirationAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, end := open(t, t.TempDir())
		defer end()
		issue := func(issuer string) Key { t.Helper(); k, err := d.NewKey(issuer); check(t, err); return k }
		invalid := func(k Key) {
			t.Helper()
			if _, _, err := d.Pair(k.Key, "Laptop"); !errors.Is(err, ErrInvalidKey) {
				t.Fatal(err)
			}
		}
		expired := issue("")
		time.Sleep(keyLifetime)
		invalid(expired)
		replaced := issue("")
		first, token := pair(t, d, "")
		invalid(replaced)

		// A browser's key does not replace the one made on the server, and only its
		// issuer can cancel it.
		recovery, invited := issue(""), issue(first.ID)
		check(t, d.CancelKey("someone", invited.ID))
		check(t, d.CancelKey(first.ID, recovery.ID))
		list, err := d.List(first.ID)
		check(t, err)
		if list.Pending != invited.ID {
			t.Fatal("cancelled by another device")
		}
		check(t, d.CancelKey(first.ID, invited.ID))
		invalid(invited)
		_, _, err = d.Pair(recovery.Key, "Recovered")
		check(t, err)

		// Only use keeps a session, and after 90 days without it is over.
		time.Sleep(IdleLimit - time.Millisecond)
		signedIn(t, d, token, true)
		time.Sleep(IdleLimit - time.Millisecond)
		signedIn(t, d, token, true)
		time.Sleep(IdleLimit)
		signedIn(t, d, token, false)
	})
}

// An open tab does not keep a session, and the session does not outlive its limit.
func TestIdleDeviceEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, end := open(t, t.TempDir())
		defer end()
		v, token := pair(t, d, "")
		s, err := d.Enter(t.Context(), token)
		check(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		dropped := make(chan string, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			d.Run(ctx, func(_ context.Context, id string) error { dropped <- id; return nil })
		}()
		start := time.Now()
		<-s.Context.Done()
		if took := time.Since(start); took < IdleLimit || took > IdleLimit+time.Second || !errors.Is(context.Cause(s.Context), ErrSignedOut) {
			t.Fatal(took, context.Cause(s.Context))
		}
		s.Leave()
		if id := <-dropped; id != v.ID {
			t.Fatal(id)
		}
		cancel()
		<-done
	})
}

// Pairing removes expired devices by itself, before the cleaning runs.
func TestPairingRemovesIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, end := open(t, t.TempDir())
		defer end()
		old, token := pair(t, d, "")
		s, err := d.Enter(t.Context(), token)
		check(t, err)
		time.Sleep(IdleLimit)
		if s.Context.Err() != nil {
			t.Fatal("ended before anything has looked")
		}
		pair(t, d, "")
		if !errors.Is(context.Cause(s.Context), ErrSignedOut) {
			t.Fatal("the request still runs")
		}
		s.Leave()
		removed, err := ids(d.db.Query(`SELECT id FROM removed_devices`))
		if err != nil || !slices.Equal(removed, []string{old.ID}) {
			t.Fatal(removed, err)
		}
	})
}

// Core hears of a removal after the last request of the device has ended, again
// until it confirms, and also after a restart.
func TestDropUntilConfirmed(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		d, end := open(t, dir)
		v, token := pair(t, d, "")
		s, err := d.Enter(t.Context(), token)
		check(t, err)
		var calls atomic.Int32
		run := func(d *Devices, answer error) (stop func()) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				d.Run(ctx, func(_ context.Context, id string) error {
					if id != v.ID {
						t.Error(id)
					}
					calls.Add(1)
					return answer
				})
			}()
			return func() { cancel(); <-done }
		}
		stop := run(d, errors.New("Core is not running"))
		check(t, d.Remove("unknown"))
		check(t, d.Remove(v.ID))
		if s.Context.Err() == nil {
			t.Fatal("the request still runs")
		}
		signedIn(t, d, token, false)
		time.Sleep(time.Hour)
		if calls.Load() != 0 {
			t.Fatal("dropped while a request was still running")
		}
		s.Leave()
		time.Sleep(10 * time.Minute)
		if n := calls.Load(); n < 10 || n > 20 {
			t.Fatalf("%d calls in ten minutes", n)
		}
		stop()
		end()

		calls.Store(0)
		d, end = open(t, dir)
		defer end()
		signedIn(t, d, token, false)
		stop = run(d, nil)
		time.Sleep(time.Hour)
		stop()
		if n := calls.Load(); n != 1 {
			t.Fatalf("%d calls after the restart", n)
		}
	})
}

// No request slips in between checking its session and the removal.
func TestRemovalWhileEntering(t *testing.T) {
	d, end := open(t, t.TempDir())
	defer end()
	for range 50 {
		v, token := pair(t, d, "")
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				s, err := d.Enter(t.Context(), token)
				if errors.Is(err, ErrSignedOut) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				defer s.Leave()
				select {
				case <-s.Context.Done():
				case <-time.After(5 * time.Second):
					t.Error("a request survived the removal of its device")
				}
			})
		}
		check(t, d.Remove(v.ID))
		wg.Wait()
	}
	if len(d.running) != 0 {
		t.Fatal("requests are still counted")
	}
}

func TestNames(t *testing.T) {
	d, end := open(t, t.TempDir())
	defer end()
	key, err := d.NewKey("")
	check(t, err)
	for _, name := range []string{"", "  ", "a\nb", "\xff", string(slices.Repeat([]rune{'ä'}, 101))} {
		if _, _, err := d.Pair(key.Key, name); !errors.Is(err, ErrName) {
			t.Errorf("%q: %v", name, err)
		}
	}
	v, _, err := d.Pair(key.Key, " "+string(slices.Repeat([]rune{'ä'}, 100))+" ")
	if err != nil || len(v.Name) != 200 {
		t.Fatal(v, err)
	}
}

func TestPreparedLookupAndClose(t *testing.T) {
	// Explicit d.Close() before state.Close().
	dir1 := t.TempDir()
	check(t, os.Chmod(dir1, 0700))
	st1, err := state.Open(dir1)
	check(t, err)
	d1 := New(st1.DB)
	v1, token1 := pair(t, d1, "")
	s1, err := d1.Enter(t.Context(), token1)
	check(t, err)
	s1.Leave()
	s2, err := d1.EnterDevice(t.Context(), v1.ID)
	check(t, err)
	s2.Leave()
	if d1.byToken == nil || d1.byID == nil {
		t.Fatalf("expected prepared lookup statements to be cached")
	}
	// Repeat lookups reuse the same prepared statements and still reflect removals.
	tokStmt, idStmt := d1.byToken, d1.byID
	signedIn(t, d1, token1, true)
	if d1.byToken != tokStmt || d1.byID != idStmt {
		t.Fatalf("prepared statements were unexpectedly replaced")
	}
	check(t, d1.Remove(v1.ID))
	signedIn(t, d1, token1, false)
	if _, err := d1.EnterDevice(t.Context(), v1.ID); !errors.Is(err, ErrSignedOut) {
		t.Fatalf("removed device still entered by id: %v", err)
	}
	check(t, d1.Close())
	if d1.byToken != nil || d1.byID != nil {
		t.Fatalf("Close did not clear prepared statements")
	}
	check(t, st1.Close())
	// Closing twice or entering on a closed DB returns cleanly.
	check(t, d1.Close())
	if _, err := d1.Enter(t.Context(), token1); err == nil {
		t.Fatalf("Enter succeeded on closed database")
	}

	// Closing state.DB directly without calling d.Close() first also succeeds cleanly.
	dir2 := t.TempDir()
	check(t, os.Chmod(dir2, 0700))
	st2, err := state.Open(dir2)
	check(t, err)
	d2 := New(st2.DB)
	v2, token2 := pair(t, d2, "")
	signedIn(t, d2, token2, true)
	s3, err := d2.EnterDevice(t.Context(), v2.ID)
	check(t, err)
	s3.Leave()
	check(t, st2.Close())
	check(t, d2.Close())
}
