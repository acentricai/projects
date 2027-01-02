package devices

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/gateway"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string) (*Devices, func()) {
	t.Helper()
	db, err := store.Open(t.Context(), dir, gateway.Schema)
	check(t, err)
	return New(db), func() { check(t, db.Close()) }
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
	d, end := open(t, storetest.Dir(t))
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
		d, end := open(t, storetest.Dir(t))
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
		d, end := open(t, storetest.Dir(t))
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
		d, end := open(t, storetest.Dir(t))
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
		var removed []string
		err = d.db.Read(t.Context(), func(tx *store.Tx) (err error) {
			removed, err = ids(tx.Query(`SELECT id FROM removed_devices`))
			return err
		})
		if err != nil || !slices.Equal(removed, []string{old.ID}) {
			t.Fatal(removed, err)
		}
	})
}

// Core hears of a removal after the last request of the device has ended, again
// until it confirms, and also after a restart.
func TestDropUntilConfirmed(t *testing.T) {
	dir := storetest.Dir(t)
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
	d, end := open(t, storetest.Dir(t))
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
	d, end := open(t, storetest.Dir(t))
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
