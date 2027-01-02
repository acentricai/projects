package loop

import (
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// notices returns what the Manager was told.
func (w *world) notices() (all []string) {
	w.t.Helper()
	for _, in := range w.inputs(w.manager) {
		if in.Kind != KindSystem || in.Delivery != team.Notice {
			w.t.Fatal("not a notice", in)
		}
		all = append(all, in.Text)
	}
	return all
}

func (w *world) halt(a team.Subject, p Problem) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error { return w.loop.halt(tx, a, p, "") })
}

// hit brings an agent to a limit of its choice.
func (w *world) hit(a team.Subject, kind provider.LimitReason, reset time.Time) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error {
		choice, _, err := team.AgentChoice(tx, a.Agent)
		if err != nil {
			return err
		}
		return w.loop.hold(tx, a, choice, &provider.LimitError{Kind: kind, WindowID: "week", ResetsAt: reset})
	})
}

// The Manager hears once of each stop, and not of each attempt.
func TestManagerHearsOfStops(t *testing.T) {
	w := newWorld(t, nil)
	w.resume(w.manager)
	told := 0
	hears := func(what string, more int) {
		t.Helper()
		if told += more; len(w.notices()) != told {
			t.Fatalf("%s: %d notices, want %d: %q", what, len(w.notices()), told, w.notices())
		}
	}
	a := w.member()
	w.halt(a, AuthenticationRequired)
	hears("a sign-in", 1)
	if text := w.notices()[0]; !strings.Contains(text, string(a.Member)) || !strings.Contains(text, a.Name) || !strings.Contains(text, string(AuthenticationRequired)) {
		t.Fatal(text)
	}
	w.halt(a, AuthenticationRequired)
	w.halt(a, ProviderUnavailable)
	hears("the same stop", 0)
	for range 3 {
		w.resume(a)
		w.halt(a, AuthenticationRequired)
	}
	hears("continued in vain before the Manager has read the notice", 0)
	w.halt(w.member(), AuthenticationRequired)
	hears("another member", 1)
	w.resume(a)
	w.halt(a, ModelUnavailable)
	hears("another problem", 1)
	_, _, err := w.begin(w.manager, "reads")
	check(t, err)
	w.resume(a)
	w.halt(a, ModelUnavailable)
	hears("the Manager has read it, and continuing did not help", 1)

	// The Manager has another account, and can move the member.
	b := w.member()
	w.use(b, w.second, true)
	w.hit(b, provider.RateLimit, time.Time{})
	hears("a rate limit, which is over in a moment", 0)
	reset := soon(time.Hour)
	w.hit(b, provider.UsageLimit, reset)
	hears("a usage limit", 1)
	if text := w.notices()[told-1]; !strings.Contains(text, string(b.Member)) || !strings.Contains(text, reset.Format(time.DateTime)) {
		t.Fatal(text)
	}
	w.hit(b, provider.UsageLimit, soon(2*time.Hour))
	w.expire(b, time.Unix(0, 0)) // It may try again, and is refused.
	w.hit(b, provider.UsageLimit, time.Time{})
	hears("the same limit", 0)
	failing := w.member()
	w.write(func(tx *store.Tx) error { return w.loop.hold(tx, failing, w.choice(), nil) })
	hears("a failure that Core repeats", 0)

	// Somebody has stopped these already, or hears of it otherwise.
	c := w.member()
	w.halt(w.helper(c), ProviderUnavailable)
	w.pause(c)
	w.halt(c, ReconciliationRequired)
	d := w.member()
	// The turn that fails now has read d before that.
	w.write(func(tx *store.Tx) error { return w.team.SetArchived(tx, d.Agent, true) })
	w.halt(d, ReconciliationRequired)
	hears("a subagent, a paused or an archived member", 0)
}

// What nobody else continues waits for a Manager that cannot work. Limits end without it,
// so they do not pile up.
func TestStoppedManager(t *testing.T) {
	for name, stop := range map[string]func(*world){
		"paused":  func(w *world) { w.pause(w.manager) },
		"stopped": func(w *world) { w.halt(w.manager, AuthenticationRequired) },
		"limited": func(w *world) { w.hit(w.manager, provider.UsageLimit, soon(time.Hour)) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, nil)
			w.resume(w.manager)
			stop(w)
			before := w.status(w.manager)
			var stuck []team.Subject
			for range 3 {
				a, b := w.member(), w.member()
				stuck = append(stuck, a)
				w.use(b, w.second, true)
				w.halt(a, AuthenticationRequired)
				w.halt(a, AuthenticationRequired)
				w.hit(b, provider.UsageLimit, soon(time.Hour))
			}
			w.write(func(tx *store.Tx) error {
				return w.loop.TellManager(tx, stuck[0], "has a Machine that failed during setup.")
			})
			all := w.notices()
			if len(all) != 4 || !strings.Contains(all[3], "has a Machine") {
				t.Fatalf("%q", all)
			}
			for i, a := range stuck {
				if !strings.Contains(all[i], string(a.Member)) || !strings.Contains(all[i], string(AuthenticationRequired)) {
					t.Fatalf("not about %s: %q", a.Member, all[i])
				}
			}
			now := w.status(w.manager)
			if now.Inputs != 4 || now.Paused != before.Paused || now.Problem != before.Problem || now.Waiting != before.Waiting {
				t.Fatalf("a notice has continued the Manager: %+v, before %+v", now, before)
			}
			// All of them arrive with its next turn.
			w.resume(w.manager)
			w.start()
			x := receive(t, w.turns)
			if n := strings.Count(x.Request.Input, "See tools member get"); n != 4 {
				t.Fatal(n, x.Request.Input)
			}
			x.Finish("done")
			w.settled(w.manager)
		})
	}
}

// At a limit of its own account the Manager is usually stopped too, but may not know it
// yet.
func TestManagerSharesLimit(t *testing.T) {
	w := newWorld(t, nil)
	w.resume(w.manager)
	for range 3 {
		w.hit(w.member(), provider.UsageLimit, soon(time.Hour))
	}
	if all := w.notices(); len(all) != 0 {
		t.Fatalf("heard of its own limit: %q", all)
	}
	other := func() (a team.Subject) {
		a = w.member()
		w.write(func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE agents SET model='other', revision=revision+1 WHERE id=?`, a.Agent)
			return err
		})
		return a
	}
	for range 3 {
		w.hit(other(), provider.UsageLimit, soon(time.Hour))
	}
	if all := w.notices(); len(all) != 1 {
		t.Fatalf("with another model it may still work: %q", all)
	}
	// Its turn with that notice is refused too, so the notice waits again.
	x, _, err := w.begin(w.manager, "refused")
	check(t, err)
	w.hit(other(), provider.UsageLimit, soon(time.Hour))
	w.write(func(tx *store.Tx) error { return w.loop.uncertain(tx, x) })
	w.hit(other(), provider.UsageLimit, soon(time.Hour))
	w.rollback(x)
	w.hit(other(), provider.UsageLimit, soon(time.Hour))
	if all := w.notices(); len(all) != 1 {
		t.Fatalf("they pile up behind its own turn: %q", all)
	}
	// The next one works.
	x, _, err = w.begin(w.manager, "fine")
	check(t, err)
	check(t, w.record(x, 1, provider.AssistantMessage{Text: "done"}, batch{}))
	check(t, w.commit(x, provider.RunCheckpoint{FinalSequence: 1}))
	w.hit(other(), provider.UsageLimit, soon(time.Hour))
	if all := w.notices(); len(all) != 2 {
		t.Fatalf("it has read the first one: %q", all)
	}
}
