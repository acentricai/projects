package api

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/linktest"
)

// Whichever way somebody reads the conversation, each turn that was given up is on
// exactly one page and after the same message.
func TestAbandonedTurnsPage(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, places.Schema, machines.Schema, commands.Schema, team.Schema, loop.Schema, messages.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	account, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	check(t, err)
	engine, err := loop.New(t.Context(), db, log, ac)
	check(t, err)
	ms := machines.New(db, log, commandRegistry{&linktest.Machine{}}, placestest.Config())
	mail, err := messages.Open(t.Context(), db, log, engine, ms, storetest.Dir(t))
	check(t, err)
	teams := team.New(log)
	write := func(fn func(*store.Tx) error) { t.Helper(); check(t, db.Write(t.Context(), fn)) }
	var who, sub, unnamed, other team.Subject
	write(func(tx *store.Tx) error {
		m, err := ms.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		choice := accounts.Choice{Account: account.ID, Model: scripted.Model}
		if other, err = teams.CreateProject(tx, team.NewProject{Name: "Test", Grants: accounts.Grants{account.ID: {scripted.Model: {}}},
			Manager: team.NewMember{Machine: m, Choice: choice}}); err != nil {
			return err
		}
		if m, err = ms.Attach(tx, id.New[id.Host]()); err != nil {
			return err
		}
		if who, err = teams.CreateMember(tx, other, team.NewMember{Name: "Test", Machine: m, Choice: choice}); err != nil {
			return err
		}
		if sub, err = teams.CreateSubagent(tx, who, team.NewSubagent{Name: "helper"}); err != nil {
			return err
		}
		unnamed, err = teams.CreateSubagent(tx, who, team.NewSubagent{})
		return err
	})

	at := func(ms int) time.Time { return time.UnixMilli(int64(ms)).UTC() }
	turns := 0
	giveUp := func(a team.Subject, ms int) (run id.Run) {
		t.Helper()
		turns++
		run = id.Run(fmt.Sprintf("r-%d", turns))
		write(func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO turns(run,agent,session,provider,account,model,reasoning,persistent,state,abandoned,abandoned_at)
 VALUES(?,?,'s','scripted',?,'m','',0,'rolled_back',1,?)`, run, a.Agent, account.ID, ms)
			return err
		})
		return run
	}
	var numbers, sent []int64 // Of the conversation, not of what agents write to each other.
	say := func(sender string, ms int) {
		t.Helper()
		write(func(tx *store.Tx) error {
			var n int64
			key := id.New[id.Message]()
			err := tx.QueryRow(`INSERT INTO messages(number,id,project,member,sender,recipient,delivery,content,at,key,digest)
 VALUES((SELECT 1+count(*) FROM messages),?,?,?,?,?,'direct','x',?,?,x'') RETURNING number`, key, who.Project, who.Member, sender, who.Agent, ms, key).Scan(&n)
			if sender == "human" {
				numbers, sent = append(numbers, n), append(sent, int64(ms))
			}
			return err
		})
	}
	handler := Messages(db, log, engine, ms, workflows.Mail{DB: db, Log: log, Accounts: ac, Team: teams, Loop: engine, Messages: mail})["GET "+memberPath+"/messages"]
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+memberPath+"/messages", handler)
	get := func(query string) (page api.Conversation) {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest("GET", "/v1/projects/"+string(who.Project)+"/members/"+string(who.Member)+"/messages"+query, nil))
		if res.Code != 200 {
			t.Fatal(query, res.Code, res.Body)
		}
		if strings.Contains(res.Body.String(), `"abandoned"`) != (turns > 0) && query == "" {
			t.Fatal(res.Body)
		}
		check(t, json.Unmarshal(res.Body.Bytes(), &page))
		return page
	}

	get("") // Without such a turn, the field is not there.
	first := giveUp(who, 1)
	if got := get("").Abandoned; !slices.Equal(got, []api.AbandonedTurn{{Turn: first, At: at(1)}}) {
		t.Fatal("before the first message", got)
	}

	// Pages have 50 messages: from the end they begin at 21 and 71, from the start at 51
	// and 101. The messages at these borders have the same time as the one before.
	const count = 120
	for i := 1; i <= count; i++ {
		ms := i * 10
		if slices.Contains([]int{21, 51, 71, 101}, i) {
			ms -= 10
		}
		say("human", ms)
		say("another agent", ms)
	}
	want := map[id.Run]api.AbandonedTurn{first: {Turn: first, At: at(1)}}
	for ms := count*10 + 5; ms >= 5; ms -= 5 { // The last turn can be given up first.
		a := api.AbandonedTurn{At: at(ms)}
		agent := who
		switch ms % 15 {
		case 5:
			agent, a.Subagent = sub, "helper"
		case 10:
			agent, a.Subagent = unnamed, string(unnamed.Agent)
		}
		for i, when := range sent {
			if when <= int64(ms) {
				a.After = numbers[i]
			}
		}
		a.Turn = giveUp(agent, ms)
		want[a.Turn] = a
	}
	giveUp(other, 300)

	seen := map[id.Run]bool{}
	pages := 0
	add := func(query string, page api.Conversation) {
		t.Helper()
		pages++
		for _, a := range page.Abandoned {
			if seen[a.Turn] {
				t.Errorf("%q has a turn again: %v", query, a)
			}
			if seen[a.Turn] = true; a != want[a.Turn] {
				t.Errorf("%q: got %v, want %v", query, a, want[a.Turn])
			}
		}
		if !slices.IsSortedFunc(page.Abandoned, func(a, b api.AbandonedTurn) int { return a.At.Compare(b.At) }) {
			t.Error("not in order", page.Abandoned)
		}
	}
	done := func(way string) {
		t.Helper()
		if pages != 3 || len(seen) != len(want) {
			t.Fatalf("%s: %d of %d turns on %d pages", way, len(seen), len(want), pages)
		}
		clear(seen)
		pages = 0
	}
	for query, more := "", true; more; {
		page := get(query)
		add(query, page)
		query, more = fmt.Sprint("?before=", page.Messages[0].Number), page.More
	}
	done("from the end")
	var last int64
	for more := true; more; {
		query := fmt.Sprint("?after=", last)
		page := get(query)
		add(query, page)
		last, more = page.Messages[len(page.Messages)-1].Number, page.More
	}
	done("from the start")

	// An open browser asks for what is new. A later message ends that page.
	query := fmt.Sprint("?after=", last)
	late := api.AbandonedTurn{Turn: giveUp(who, 2000), After: last, At: at(2000)}
	if got := get(query).Abandoned; !slices.Contains(got, late) {
		t.Fatal("not told about the new one", got)
	}
	say("human", 2010)
	if got := get(query).Abandoned; !slices.Contains(got, late) {
		t.Fatal("moved by a later message", got)
	}
	if got := get(fmt.Sprint("?after=", numbers[count])).Abandoned; len(got) != 0 {
		t.Fatal("again after a later message", got)
	}
}
