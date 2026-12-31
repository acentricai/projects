package loop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// register adds an account that the project may use.
func (w *world) register(name string) id.Account {
	w.t.Helper()
	a, err := w.accounts.Register(w.t.Context(), name, name, storetest.Dir(w.t))
	check(w.t, err)
	w.grants[a.ID] = map[string]*accounts.ModelGrant{scripted.Model: {}}
	w.write(func(tx *store.Tx) error { return w.team.SetGrants(tx, w.manager.Project, w.grants) })
	return a.ID
}

// use saves another account for a member. Told is false for a caller that forgets
// to say so.
func (w *world) use(a team.Subject, account id.Account, told bool) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE members SET account=? WHERE id=?`, account, a.Member)
		if err == nil {
			_, err = tx.Exec(`UPDATE agents SET revision=revision+1 WHERE id=?`, a.Agent)
		}
		if told {
			err = errors.Join(err, w.loop.ChoiceChanged(tx, []id.Agent{a.Agent}))
		}
		return err
	})
}

func (w *world) helper(a team.Subject) (b team.Subject) {
	w.t.Helper()
	w.write(func(tx *store.Tx) (err error) {
		b, err = w.team.CreateSubagent(tx, a, team.NewSubagent{Name: "helper"})
		return err
	})
	return b
}

func (w *world) fail(err error) { w.failure.Store(&err) }

func (w *world) waiting(a team.Subject) (x wait) {
	w.t.Helper()
	w.read(func(tx *store.Tx) (err error) { x, err = readWait(tx, a.Agent); return err })
	return x
}

// expire moves the time of a wait. A known reset has passed then.
func (w *world) expire(a team.Subject, due time.Time) {
	w.t.Helper()
	w.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE waits SET due=?, reset=min(reset, 1) WHERE agent=?`, due.UnixMilli(), a.Agent)
		tx.AfterCommit(w.loop.signal)
		return err
	})
}

// journal returns what the events of one type say, oldest first.
func (w *world) journal(kind events.Type) (all []map[string]string) {
	w.t.Helper()
	w.read(func(tx *store.Tx) error {
		list, err := events.New().Journal(tx, w.manager.Project, 0, 100)
		for _, e := range list {
			if e.Type == kind {
				data := map[string]string{}
				check(w.t, json.Unmarshal(e.Data, &data))
				all = append(all, data)
			}
		}
		return err
	})
	return all
}

// limits is a fresh look at an account.
func limits(a id.Account, windows ...accounts.LimitWindow) accounts.Limits {
	return accounts.Limits{Account: a, CheckedAt: time.Now(), Windows: windows}
}

// soon is a time as it is stored.
func soon(d time.Duration) time.Time { return time.Now().Add(d).UTC().Truncate(time.Millisecond) }

// limited brings an agent to a limit.
func limited(w *world, reset time.Time) team.Subject {
	w.t.Helper()
	a := w.member()
	w.fail(&provider.LimitError{Kind: provider.UsageLimit, WindowID: "week", ResetsAt: reset})
	w.start()
	w.send(a, "one", team.Direct)
	w.stopped(a, LimitReached)
	return a
}

// Nothing goes to an account at its limit, until the limit renews and the provider
// confirms it. This also holds for a direct message, and after a crash.
func TestLimit(t *testing.T) {
	w := newWorld(t, nil)
	reset := soon(time.Hour)
	a := limited(w, reset)
	if st := w.status(a); st.Waiting != Limit || st.WaitReason != "usage" || !st.Until.Equal(reset) || !st.NextCheck.Equal(reset) || st.Activity != Idle || st.Inputs != 1 {
		t.Fatal(st)
	}
	w.send(a, "two", team.Notice)
	w.send(a, "three", team.Direct)
	w.restart()
	quiet(t, "asked before the limit renews", w.probes)
	due := soon(200 * time.Millisecond)
	w.expire(a, due)
	p := receive(t, w.probes)
	if now := time.Now(); now.Before(due) {
		t.Fatalf("checked the limit %s before it was due", due.Sub(now))
	}
	if p.account != w.account || p.model != scripted.Model {
		t.Fatal("checked the wrong account or model")
	}
	if st := w.status(a); st.Activity != Idle || st.Problem != LimitReached || !st.Until.IsZero() || !st.NextCheck.IsZero() {
		t.Fatal(st)
	}
	reset = soon(2 * time.Hour)
	p.limits <- limits(w.account, accounts.LimitWindow{ID: "week", Exhausted: true, ResetsAt: reset})
	w.wait(a, "waiting for the new time", func(st Status) bool { return st.Until.Equal(reset) })
	w.expire(a, time.Now())
	p = receive(t, w.probes)
	w.send(a, "four", team.Notice)
	quiet(t, "gave up the question for a message", p.gone)
	quiet(t, "started without an answer", w.turns)
	p.limits <- limits(w.account, accounts.LimitWindow{ID: "week"})
	x := receive(t, w.turns)
	if n := strings.Count(x.Request.Input, "input "); n != 4 {
		t.Fatal("lost an input", x.Request.Input)
	}
	x.Finish("done")
	w.settled(a)
	if log := w.journal(events.MemberLimitReached); len(log) != 1 || log[0]["account"] != string(w.account) || log[0]["model"] != scripted.Model || log[0]["reason"] != "usage" || log[0]["resets_at"] == "" {
		t.Fatal(log)
	}
	if w.waiting(a) != (wait{}) || len(w.journal(events.MemberFailed)) != 0 {
		t.Fatal("the limit left something behind")
	}
}

// An answer that comes late says nothing about an agent that was switched, paused or
// resumed meanwhile.
func TestLateLimitAnswer(t *testing.T) {
	full := func(w *world) accounts.Limits {
		return limits(w.account, accounts.LimitWindow{ID: "week", Exhausted: true, ResetsAt: soon(time.Hour)})
	}
	start := func(t *testing.T) (*world, team.Subject, id.Account, probe) {
		w := newWorld(t, nil)
		other := w.register("scripted")
		a := limited(w, soon(time.Hour))
		w.expire(a, time.Now())
		return w, a, other, receive(t, w.probes)
	}
	finish := func(w *world, a team.Subject, account id.Account) {
		w.t.Helper()
		receive(w.t, w.turns).Finish("done")
		w.settled(a)
		if log := w.transcript(a); log[len(log)-1].Choice.Account != account {
			w.t.Fatal(log)
		}
		quiet(w.t, "asked again", w.probes)
	}
	t.Run("switched", func(t *testing.T) {
		w, a, other, p := start(t)
		w.use(a, other, true)
		if st := w.status(a); st.Waiting != Ready || st.Problem != "" || st.WaitReason != "" || !st.Until.IsZero() || !st.NextCheck.IsZero() {
			t.Fatal(st)
		}
		p.limits <- full(w)
		w.send(a, "notice", team.Notice)
		quiet(t, "a new choice alone continued the agent", w.turns)
		if st := w.status(a); st.Waiting != Ready {
			t.Fatal(st)
		}
		w.send(a, "two", team.Direct)
		finish(w, a, other)
	})
	t.Run("switched and resumed", func(t *testing.T) {
		w, a, other, p := start(t)
		w.use(a, other, true)
		w.resume(a)
		receive(t, p.gone) // The turn does not wait for the answer.
		finish(w, a, other)
	})
	t.Run("switched and back", func(t *testing.T) {
		w, a, _, p := start(t)
		w.write(func(tx *store.Tx) error { return w.loop.ChoiceChanged(tx, []id.Agent{a.Agent}) })
		p.limits <- full(w)
		quiet(t, "asked again", w.probes)
		if st := w.status(a); st.Waiting != Ready {
			t.Fatal(st)
		}
		w.resume(a)
		finish(w, a, w.account)
	})
	t.Run("switched without a word", func(t *testing.T) {
		w, a, other, p := start(t)
		w.use(a, other, false)
		p.limits <- full(w)
		finish(w, a, other)
	})
	t.Run("resumed", func(t *testing.T) {
		w, a, _, _ := start(t)
		w.resume(a)
		finish(w, a, w.account)
	})
	t.Run("paused", func(t *testing.T) {
		w, a, _, p := start(t)
		before := w.waiting(a)
		w.pause(a)
		if st := w.status(a); st.Activity != Paused || st.Waiting != "" || !st.Until.IsZero() || !st.NextCheck.IsZero() {
			t.Fatal(st)
		}
		p.limits <- full(w)
		quiet(t, "asked for a paused agent", w.probes)
		if w.waiting(a) != before {
			t.Fatal("changed a paused agent")
		}
		w.send(a, "two", team.Direct)
		p = receive(t, w.probes)
		quiet(t, "a message ignored the limit", w.turns)
		p.limits <- limits(w.account)
		finish(w, a, w.account)
	})
}

// If nobody knows when a limit renews, the agent asks at growing intervals. Not
// getting an answer does not mean that it is over.
func TestLimitWithoutTime(t *testing.T) {
	w := newWorld(t, nil)
	a := limited(w, time.Time{})
	delayed := func(attempts int, d time.Duration) {
		t.Helper()
		w.wait(a, "waiting", func(Status) bool { return w.waiting(a).attempts == attempts })
		if left := time.Until(moment(w.waiting(a).due)); left > d || left < d-5*time.Second {
			t.Fatal(left)
		}
		if st := w.status(a); st.Problem != LimitReached || !st.Until.IsZero() || !st.NextCheck.Equal(moment(w.waiting(a).due)) {
			t.Fatal("made up a time", st)
		}
	}
	delayed(1, 30*time.Second)
	w.expire(a, time.Now())
	receive(t, w.probes).err <- provider.ErrLimitsUnavailable
	delayed(2, time.Minute)
	w.expire(a, time.Now())
	receive(t, w.probes).limits <- accounts.Limits{Account: w.account, CheckedAt: time.Now(), Unavailable: provider.LimitsUnsupported}
	delayed(3, 2*time.Minute)
	reset := soon(time.Hour)
	w.expire(a, time.Now())
	receive(t, w.probes).limits <- limits(w.account, accounts.LimitWindow{ID: "week", Exhausted: true, ResetsAt: reset})
	w.wait(a, "waiting for the time", func(st Status) bool { return st.Until.Equal(reset) })
	// The next turn has to report this, because somebody must sign in.
	w.expire(a, time.Now())
	receive(t, w.probes).err <- provider.ErrNotSignedIn
	receive(t, w.turns).Finish("done")
	w.settled(a)
}

// Claude can refuse a turn without saying when to come back. Its usage says it, and
// then the agent goes on by itself after that time.
func TestLimitTimeFromUsage(t *testing.T) {
	for name, limit := range map[string]*provider.LimitError{
		"window named":  {Kind: provider.UsageLimit, WindowID: "five_hour"},
		"nothing named": {Kind: provider.RateLimit},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, nil)
			a := w.member()
			w.fail(limit)
			w.start()
			w.send(a, "one", team.Direct)
			w.stopped(a, LimitReached)
			w.expire(a, time.Now())
			reset := soon(time.Hour)
			receive(t, w.probes).limits <- limits(w.account, accounts.LimitWindow{ID: "seven_day"}, accounts.LimitWindow{ID: "five_hour", Exhausted: true, ResetsAt: reset})
			w.wait(a, "waiting for the time", func(st Status) bool { return st.Until.Equal(reset) })
			quiet(t, "started before the limit renews", w.turns)
			w.expire(a, time.Now())
			receive(t, w.probes).limits <- limits(w.account, accounts.LimitWindow{ID: "seven_day"}, accounts.LimitWindow{ID: "five_hour"})
			receive(t, w.turns).Finish("done")
			w.settled(a)
		})
	}
}

func TestAfterLimit(t *testing.T) {
	yes, no := new(true), new(false)
	now := time.Now()
	reset := now.Add(time.Hour)
	const over, retry = "over", "retry"
	window := func(x accounts.LimitWindow) func(*accounts.Limits) {
		return func(l *accounts.Limits) { l.Windows = append(l.Windows, x) }
	}
	pool := func(x accounts.LimitPool) func(*accounts.Limits) {
		return func(l *accounts.Limits) { l.Pools = append(l.Pools, x) }
	}
	usage := wait{reason: Limit, account: "a", model: "m", kind: provider.UsageLimit, window: "week", attempts: 2}
	with := func(change func(*wait)) wait { w := usage; change(&w); return w }
	long := with(func(w *wait) { w.attempts = limitTries })
	past := with(func(w *wait) { w.reset = now.Add(-time.Minute).UnixMilli() })
	rate := with(func(w *wait) { w.kind, w.window = provider.RateLimit, "" })
	spend := with(func(w *wait) { w.kind, w.window = provider.SpendLimitReached, "" })
	for _, x := range []struct {
		name string
		w    wait
		see  func(*accounts.Limits)
		want string
	}{
		{"nothing is used up", usage, window(accounts.LimitWindow{ID: "week"}), over},
		{"another window", usage, window(accounts.LimitWindow{ID: "day", Exhausted: true, ResetsAt: reset}), over},
		{"another model", usage, window(accounts.LimitWindow{ID: "week", Models: []string{"x"}, Exhausted: true}), over},
		{"this model", usage, window(accounts.LimitWindow{ID: "week", Models: []string{"x", "m"}, Exhausted: true}), retry},
		{"used up for longer", usage, window(accounts.LimitWindow{ID: "week", Exhausted: true, ResetsAt: reset}), "until"},
		{"used up without a time", usage, window(accounts.LimitWindow{ID: "week", Exhausted: true}), retry},
		{"numbers from before the reset", usage, window(accounts.LimitWindow{ID: "week", NeedsRefresh: true}), retry},
		{"any window, if none was named", rate, window(accounts.LimitWindow{ID: "day", Exhausted: true, ResetsAt: reset}), "until"},
		{"another account", usage, func(l *accounts.Limits) { l.Account = "b" }, retry},
		{"looked at before the reset", past, func(l *accounts.Limits) { l.CheckedAt = now.Add(-time.Hour) }, retry},
		{"never looked at", usage, func(l *accounts.Limits) { l.CheckedAt = time.Time{} }, retry},
		{"unknown", usage, func(l *accounts.Limits) { l.Unavailable = provider.LimitsUnsupported }, retry},
		{"unknown after the reset", past, func(l *accounts.Limits) { l.Unavailable = provider.LimitsUnsupported }, over},
		{"unknown for long", long, func(l *accounts.Limits) { l.Unavailable = provider.LimitsNotReported }, over},
		{"unknown for long, but nothing is allowed", long, func(l *accounts.Limits) { l.Unavailable, l.OrdinaryUsageAllowed = provider.LimitsNotReported, no }, retry},
		{"numbers from before a known reset", past, window(accounts.LimitWindow{ID: "week", NeedsRefresh: true}), over},
		{"old numbers, and another window is used up", rate, func(l *accounts.Limits) {
			l.Windows = []accounts.LimitWindow{{ID: "day", NeedsRefresh: true}, {ID: "week", Exhausted: true, ResetsAt: reset}}
		}, "until"},
		{"used up for long without a time", long, window(accounts.LimitWindow{ID: "week", Exhausted: true}), retry},
		{"unknown rate limit", rate, func(l *accounts.Limits) { l.Unavailable = provider.LimitsUnsupported }, over},
		{"no money left", spend, pool(accounts.LimitPool{ID: "p", SpendControlReached: yes, IndividualLimit: &provider.SpendLimit{ResetsAt: reset}}), "until"},
		{"no money left without a time", spend, pool(accounts.LimitPool{ID: "p", SpendControlReached: yes}), retry},
		{"money left", spend, pool(accounts.LimitPool{ID: "p", SpendControlReached: no}), over},
		{"money is not what was refused", usage, pool(accounts.LimitPool{ID: "p", SpendControlReached: yes}), over},
		{"money of another pool", with(func(w *wait) { w.kind, w.window = provider.SpendLimitReached, "q" }), pool(accounts.LimitPool{ID: "p", SpendControlReached: yes}), over},
		{"nothing is allowed", usage, func(l *accounts.Limits) { l.OrdinaryUsageAllowed = no }, retry},
		{"only extra usage is allowed", usage, func(l *accounts.Limits) { l.OrdinaryUsageAllowed, l.ExtraUsageEnabled = no, yes }, over},
	} {
		l := accounts.Limits{Account: "a", CheckedAt: now}
		x.see(&l)
		got := x.w.after(l, now)
		expected := x.w
		switch x.want {
		case over:
			expected.due = 0
		case retry:
			expected.due, expected.attempts = now.Add(backoff(limitDelay, x.w.attempts)).UnixMilli(), x.w.attempts+1
		default:
			expected.due, expected.reset, expected.attempts = reset.UnixMilli(), reset.UnixMilli(), 3
		}
		if got != expected {
			t.Errorf("%s: got %+v, want %+v", x.name, got, expected)
		}
	}
}

// If the provider never says whether a limit is over, a turn finds out: at once after
// a known time, otherwise after about half an hour, and then at most 15 minutes after
// each refusal. That is one limit, so it is reported once.
func TestLimitUnknown(t *testing.T) {
	failure := func(p probe) { p.err <- provider.ErrLimitsUnavailable }
	nothing := func(p probe) {
		p.limits <- accounts.Limits{Account: p.account, CheckedAt: time.Now(), Unavailable: provider.LimitsNotReported}
	}
	for _, x := range []struct {
		name   string
		known  bool
		answer func(probe)
		checks int
	}{
		{"no answer after a known time", true, failure, 1},
		{"nothing reported after a known time", true, nothing, 1},
		{"no answer", false, failure, limitTries},
		{"nothing reported", false, nothing, limitTries},
	} {
		t.Run(x.name, func(t *testing.T) {
			w := newWorld(t, nil)
			reset := time.Time{}
			if x.known {
				reset = soon(time.Hour)
			}
			a := limited(w, reset)
			next := func() time.Duration { return time.Until(moment(w.waiting(a).due)) }
			var waited time.Duration
			for i := range x.checks {
				if i > 0 {
					w.wait(a, "waiting again", func(Status) bool { return w.waiting(a).attempts == i+1 })
				}
				if !x.known {
					waited += next()
				}
				quiet(t, "a turn too early", w.turns)
				w.fail(&provider.LimitError{Kind: provider.UsageLimit, WindowID: "week"}) // Of the next turn.
				w.expire(a, time.Now())
				x.answer(receive(t, w.probes))
			}
			if !x.known && (waited < 25*time.Minute || waited > 35*time.Minute) {
				t.Fatal("waited", waited)
			}
			w.wait(a, "refused again", func(Status) bool { return w.failure.Load() == nil && next() > 0 })
			if d := next(); d > maxDelay {
				t.Fatal("the next look is in", d)
			}
			// Later there is one try for each look.
			for w.waiting(a).attempts < limitTries {
				n := w.waiting(a).attempts
				w.expire(a, time.Now())
				x.answer(receive(t, w.probes))
				w.wait(a, "waiting again", func(Status) bool { return w.waiting(a).attempts == n+1 })
			}
			for range 3 {
				n := w.waiting(a).attempts
				w.fail(&provider.LimitError{Kind: provider.UsageLimit, WindowID: "week"})
				w.expire(a, time.Now())
				x.answer(receive(t, w.probes))
				w.wait(a, "refused again", func(Status) bool { return w.waiting(a).attempts == n+1 })
				if d := next(); w.failure.Load() != nil || d > maxDelay || d < maxDelay-5*time.Second {
					t.Fatal("the next look is in", d)
				}
			}
			w.expire(a, time.Now())
			x.answer(receive(t, w.probes))
			turn := receive(t, w.turns)
			if !strings.Contains(turn.Request.Input, "input one") {
				t.Fatal("lost the input", turn.Request.Input)
			}
			turn.Finish("done")
			w.settled(a)
			if log := w.journal(events.MemberLimitReached); len(log) != 1 {
				t.Fatal(log)
			}
		})
	}
}

// Antigravity fails without saying that a limit is the reason. Only its own numbers
// for this model prove it.
func TestLimitEvidence(t *testing.T) {
	w := newWorld(t, nil)
	account := w.register("antigravity")
	choice := accounts.Choice{Account: account, Model: scripted.Model}
	failure := errors.New("usage limit exceeded")
	mine := accounts.LimitWindow{ID: "mine", Models: []string{scripted.Model}, Exhausted: true, ResetsAt: soon(time.Hour)}
	explain := func(failure error, x accounts.LimitWindow) *provider.LimitError {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		defer func() { cancel(); <-done }()
		go func() {
			defer close(done)
			select {
			case p := <-w.probes:
				p.limits <- limits(account, x)
			case <-ctx.Done():
			}
		}()
		err := w.loop.explain(ctx, admission{choice: choice, grants: w.grants}, failure)
		if !errors.Is(err, failure) {
			t.Fatal("lost the failure", err)
		}
		limit, _ := errors.AsType[*provider.LimitError](err)
		return limit
	}
	other, stale, left, vague := mine, mine, mine, mine
	other.Models, stale.NeedsRefresh, left.Exhausted, vague.Models = []string{"other"}, true, false, nil
	for _, x := range []accounts.LimitWindow{other, stale, left, vague} {
		if limit := explain(failure, x); limit != nil {
			t.Error("guessed a limit from", x)
		}
	}
	for _, err := range []error{provider.ErrNotSignedIn, context.Canceled} {
		if explain(err, mine) != nil {
			t.Error("took this for a limit:", err)
		}
	}
	if limit := explain(failure, mine); limit == nil || limit.WindowID != "mine" || !limit.ResetsAt.Equal(mine.ResetsAt) {
		t.Fatal(limit)
	}

	a, b := w.member(), w.member()
	w.use(a, account, true)
	w.fail(failure)
	w.start()
	w.send(a, "one", team.Direct)
	receive(t, w.probes).limits <- limits(account, mine)
	w.wait(a, "at the limit", func(st Status) bool { return st.Problem == LimitReached && st.Until.Equal(mine.ResetsAt) })
	w.fail(failure)
	w.send(b, "one", team.Direct)
	w.stopped(b, ProviderUnavailable)
	quiet(t, "asked about the limits of another provider", w.probes)
}

// A limit can come in the middle of a turn. What the turn did is not lost, and not
// done again.
func TestLimitDuringTurn(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	tool := called(t, w, x, "one")
	close(tool.done)
	reset := soon(time.Hour)
	var limit error = &provider.LimitError{Kind: provider.UsageLimit, ResetsAt: reset}
	w.reason.Store(&limit)
	x.Lose(provider.NativeRunInterrupted, "")
	w.wait(a, "at the limit", func(st Status) bool {
		return st.Phase == "" && st.Problem == LimitReached && st.Until.Equal(reset) && st.Inputs == 1
	})
	w.resume(a)
	y := receive(t, w.turns)
	if y.Config.ID != x.Config.ID || !strings.Contains(y.Request.Input, "input one") || !strings.Contains(y.Request.Input, "completed") {
		t.Fatal(y.Request.Input)
	}
	y.Finish("done")
	w.settled(a)
}

// The agent was switched while its last turn ran into a limit of the old choice. The
// next turn does not wait for that.
func TestLimitOfOldChoice(t *testing.T) {
	w := newWorld(t, nil)
	other := w.register("scripted")
	a := w.member()
	w.start()
	w.send(a, "one", team.Direct)
	x := receive(t, w.turns)
	w.use(a, other, true)
	var limit error = &provider.LimitError{Kind: provider.UsageLimit, ResetsAt: soon(time.Hour)}
	w.reason.Store(&limit)
	x.Lose(provider.NativeRunInterrupted, "")
	y := receive(t, w.turns)
	if !strings.Contains(y.Request.Input, "input one") || w.waiting(a) != (wait{}) || len(w.journal(events.MemberLimitReached)) != 0 {
		t.Fatal(y.Request.Input, w.waiting(a))
	}
	y.Finish("done")
	w.settled(a)
}

// What is stored decides about the next check: what was refused, and how often. Other
// failures before it do not count.
func TestHold(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	hold := func(limit *provider.LimitError) wait {
		t.Helper()
		w.write(func(tx *store.Tx) error { return w.loop.hold(tx, a, w.choice(), limit) })
		return w.waiting(a)
	}
	hold(nil)
	if x := hold(nil); x.reason != Failure || x.attempts != 2 {
		t.Fatal(x)
	}
	limit := &provider.LimitError{Kind: provider.SpendLimitReached, WindowID: "week"}
	x := hold(limit)
	if left := time.Until(moment(x.due)); left > limitDelay || left < limitDelay-5*time.Second {
		t.Fatal(left)
	}
	x.due = 0
	if x != (wait{reason: Limit, attempts: 1, account: w.account, model: scripted.Model, kind: provider.SpendLimitReached, window: "week"}) {
		t.Fatal(x)
	}
	if x = hold(limit); x.attempts != 2 {
		t.Fatal(x)
	}
	// The time has come, but nobody has asked yet.
	w.send(a, "one", team.Notice)
	w.expire(a, time.Now().Add(-time.Second))
	_, _, err := w.begin(a, "run")
	want(t, err, errChanged)
}

// While nobody knows how the turn ended, its limit is kept. It is not replaced by
// the shorter delay of a failure.
func TestLimitWhileUncertain(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	w.send(a, "one", team.Direct)
	x, _, err := w.begin(a, "run")
	check(t, err)
	reset := soon(time.Hour)
	w.write(func(tx *store.Tx) error {
		return errors.Join(w.loop.hold(tx, a, w.choice(), &provider.LimitError{Kind: provider.UsageLimit, ResetsAt: reset}), w.loop.uncertain(tx, x))
	})
	failure := errors.Join(ErrUnsettled, &provider.LimitError{Kind: provider.UsageLimit, ResetsAt: reset}, provider.ErrWorkerLost)
	check(t, w.loop.failed(t.Context(), admission{Subject: a, choice: w.choice()}, failure))
	if x := w.waiting(a); x.reason != Limit || x.attempts != 1 || !moment(x.due).Equal(reset) {
		t.Fatal(x)
	}
	if st := w.status(a); st.Waiting != Recovery {
		t.Fatal(st)
	}
	w.rollback(x)
	if st := w.status(a); st.Waiting != Limit || !st.Until.Equal(reset) {
		t.Fatal(st)
	}
}

// The parent learns once that a subagent cannot continue. It hears nothing of a
// failure that is tried again, or of a limit.
func TestSubagentStops(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	b := w.helper(a)
	w.busy.Store(3)
	w.start()
	w.send(b, "one", team.Direct)
	w.wait(b, "delayed", func(st Status) bool { return st.Waiting == Failure })
	w.fail(&provider.LimitError{Kind: provider.RateLimit})
	w.stopped(b, LimitReached)
	quiet(t, "woke the parent", w.turns)
	if n := len(w.inputs(a)); n != 0 {
		t.Fatal(n)
	}
	w.fail(provider.ErrNotSignedIn)
	w.resume(b)
	x := receive(t, w.turns)
	for _, part := range []string{"helper", string(b.Agent), string(AuthenticationRequired)} {
		if !strings.Contains(x.Request.Input, part) {
			t.Fatal(x.Request.Input)
		}
	}
	x.Finish("done")
	w.settled(a)
	w.stopped(b, AuthenticationRequired)
	if all := w.inputs(a); len(all) != 1 || all[0].Kind != KindSystem || all[0].Delivery != team.Notice {
		t.Fatal(all)
	}
	if len(w.journal(events.MemberFailed))+len(w.journal(events.MemberLimitReached)) != 0 {
		t.Fatal("a subagent is not the member")
	}
}

// The same uncertain turn can stop an agent again after each restart.
func TestRepeatedProblem(t *testing.T) {
	w := newWorld(t, nil)
	a := w.member()
	b := w.helper(a)
	halt := func(x team.Subject, p Problem) {
		t.Helper()
		w.write(func(tx *store.Tx) error { return w.loop.halt(tx, x, p, "") })
	}
	w.send(b, "one", team.Direct)
	_, _, err := w.begin(b, "run")
	check(t, err)
	halt(b, ReconciliationRequired)
	w.resume(b)
	halt(b, ReconciliationRequired)
	if n := len(w.inputs(a)); n != 1 {
		t.Fatal("notices", n)
	}
	halt(b, AuthenticationRequired)
	if n := len(w.inputs(a)); n != 2 {
		t.Fatal("notices", n)
	}
	halt(a, ProviderUnavailable)
	halt(a, ProviderUnavailable)
	halt(a, ModelUnavailable)
	w.resume(a)
	halt(a, ModelUnavailable)
	var got []string
	for _, data := range w.journal(events.MemberFailed) {
		got = append(got, data["reason"])
	}
	equal(t, "reasons", got, "provider_unavailable", "model_unavailable", "model_unavailable")
}

// A new choice ends what the old one caused, and nothing else.
func TestChoiceChanged(t *testing.T) {
	w := newWorld(t, nil)
	for _, p := range []Problem{SelectionDenied, AuthenticationRequired, ModelUnavailable, ProviderUnavailable, ArchiveUnavailable, ReconciliationRequired, ImagesUnavailable} {
		a, b := w.member(), w.member()
		w.write(func(tx *store.Tx) error {
			return errors.Join(w.loop.halt(tx, a, p, ""), w.loop.halt(tx, b, p, ""), w.loop.ChoiceChanged(tx, []id.Agent{a.Agent}))
		})
		stays := p == ReconciliationRequired || p == ImagesUnavailable
		if got := w.status(a).Problem; got == p != stays || w.status(b).Problem != p {
			t.Error(p, "became", got)
		}
	}
	a, b := w.member(), w.member()
	w.write(func(tx *store.Tx) error {
		return errors.Join(w.loop.hold(tx, a, w.choice(), nil), w.loop.hold(tx, b, w.choice(), nil), w.loop.ChoiceChanged(tx, []id.Agent{a.Agent}))
	})
	if w.waiting(a) != (wait{}) || w.waiting(b).reason != Failure {
		t.Fatal(w.waiting(a), w.waiting(b))
	}
	// This limit is over already, so nothing has to continue the agent.
	w.write(func(tx *store.Tx) error {
		return w.loop.hold(tx, a, w.choice(), &provider.LimitError{Kind: provider.RateLimit})
	})
	w.expire(a, time.Unix(0, 0))
	w.write(func(tx *store.Tx) error { return w.loop.ChoiceChanged(tx, []id.Agent{a.Agent}) })
	if w.waiting(a) != (wait{}) {
		t.Fatal(w.waiting(a))
	}
}
