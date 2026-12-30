package app

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// Run without -race on a quiet machine:
// JOIN_LOAD=1 go test -count=1 -run TestHundredAgents -v ./core/internal/app
// Queue all 100 turns before starting the dispatcher. Probe the shared writer
// as an unrelated API client would. Do not depend on host-specific timings in CI.
func TestHundredAgents(t *testing.T) {
	if os.Getenv("JOIN_LOAD") == "" {
		t.Skip("set JOIN_LOAD=1 to measure the writer")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const count = 100
	finished := make(chan struct{}, count)
	play := func(x *scripted.Turn) {
		x.Call(provider.ToolCall{ID: "reply", Name: "send_message", Arguments: []byte(`{"to":"human","content":"answer"}`)})
		x.Finish("done")
		finished <- struct{}{}
	}
	s := openSystem(t, storetest.Dir(t), storetest.Dir(t), play)
	var agents []team.Subject
	for i := range count {
		check(t, s.db.Write(ctx, func(tx *store.Tx) error {
			n := team.NewMember{Name: fmt.Sprintf("Agent %d", i), Machine: id.New[id.Machine](), Choice: accounts.Choice{Account: s.account, Model: scripted.Model}}
			var who team.Subject
			var err error
			if i == 0 {
				who, err = s.group.CreateProject(tx, team.NewProject{Name: "load", Manager: n, Grants: accounts.Grants{s.account: {scripted.Model: {}}}})
			} else {
				who, err = s.group.CreateMember(tx, agents[0], n)
			}
			if err != nil {
				return err
			}
			agents = append(agents, who)
			owner, err := team.Resolve(tx, team.Owner(who.Project))
			if err != nil {
				return err
			}
			_, err = s.native.Mail.Append(tx, messages.Draft{From: owner, To: string(who.Member), Key: n.Name, Content: "start"})
			return err
		}))
	}
	s.start(t)
	var samples []time.Duration
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for n := 0; n < count; {
		select {
		case <-ctx.Done():
			t.Fatalf("only %d turns finished", n)
		case <-finished:
			n++
		case <-tick.C:
			start := time.Now()
			check(t, s.db.Write(ctx, func(*store.Tx) error { samples = append(samples, time.Since(start)); return nil }))
		}
	}
	if len(samples) == 0 {
		t.Fatal("no writer probes")
	}
	slices.Sort(samples)
	t.Logf("%d probes, wait including BEGIN: p50 %s, p99 %s, max %s", len(samples), samples[len(samples)/2], samples[(len(samples)*99-1)/100], samples[len(samples)-1])
	check(t, s.db.Read(ctx, func(tx *store.Tx) error {
		for _, who := range agents {
			rows, err := messages.WithHuman(tx, who.Member, 0, 3)
			if err != nil {
				return err
			}
			if len(rows) != 2 || rows[1].Content != "answer" {
				return fmt.Errorf("missing or repeated send for %s", who.Member)
			}
		}
		return nil
	}))
}
