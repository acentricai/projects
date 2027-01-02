package tools

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func TestAutomationTriggerCLI(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, places.Schema, machines.Schema, automations.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	account, err := ac.Register(t.Context(), "scripted", "test", storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	ms := machines.New(db, log, nil, placestest.Config())
	rules := automations.New(db, log, nil, nil, ms.Ready)
	var mgr team.Subject
	err = db.Write(t.Context(), func(tx *store.Tx) error {
		m, err := ms.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		choice := accounts.Choice{Account: account.ID, Model: scripted.Model}
		mgr, err = team.New(log).CreateProject(tx, team.NewProject{Name: "test", Manager: team.NewMember{Machine: m, Choice: choice}, Grants: accounts.Grants{choice.Account: {choice.Model: {}}}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cli := automationCLI{origin: "https://hooks.example/"}
	call := func(want error, op string, stdin []byte, args ...string) any {
		t.Helper()
		var out any
		err := db.Write(t.Context(), func(tx *store.Tx) error {
			a, err := rules.Access(tx, team.Agent(mgr.Agent))
			if err != nil {
				return err
			}
			out, err = cli.run(a, "automation "+op, args, stdin)
			return err
		})
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", op, err, want)
		}
		return out
	}
	for _, flags := range [][]string{
		{"--path", "~/script.sh"}, {"--bash", "-"}, {"--wake", "x", "--timeout", "1m"}, {"--wake", "x", "--bash", "y"}, {"--bash", "x", "--timeout", "0s"},
		{"--wake", "x", "--manual=false"}, {"--wake", "x", "--manual", "--every", "1m"}, {"--wake", "x", "--at", "12:00"}, {"--wake", "x", "--in", "1ns"}, {"--bash", "x", "--every", "-1s"},
		{"--wake", "x", "--in", "1m", "--at", "2099-01-01T00:00:00Z"}, {"--wake", "x", "--cron", ""}, {"--bash", "x", "--timezone", "UTC"},
		{"--bash", "x", "--event", "member.idle", "--every", "2m"}, {"--wake", "x", "--event", "command.started"}, {"--wake", "x", "--event-member", "self"},
	} {
		call(automations.ErrInvalid, "create", nil, append([]string{"--name", "bad"}, flags...)...)
	}
	d := call(nil, "create", []byte("echo test"), "--name", "test", "--bash", "-", "--timeout", "2s", "--enabled=false").(automationView)
	if d.Enabled || d.Action.(map[string]string)["timeout"] != "2s" {
		t.Fatal("wrong action")
	}
	call(nil, "enable", nil, d.ID)
	multi := call(nil, "update", nil, d.ID, "--event", "member.failed", "--event", "member.idle", "--event", "member.failed").(automationView)
	if len(multi.When["events"].([]events.Type)) != 2 {
		t.Fatal("repeated types")
	}
	call(nil, "update", nil, d.ID, "--manual")
	token := []byte(rand.Text() + "\r\n")
	supplied := call(nil, "update", token, d.ID, "--webhook", "bearer", "--webhook-secret-stdin").(automationView)
	if supplied.Secret != "" || !strings.HasPrefix(supplied.WebhookURL, "https://hooks.example/webhooks/") {
		t.Fatal("invalid webhook view")
	}
	call(automations.ErrInvalid, "update", token, d.ID, "--rotate-secret", "--webhook-secret-stdin")
	if call(nil, "update", nil, d.ID, "--rotate-secret").(automationView).Secret == "" || call(nil, "get", nil, d.ID).(automationView).Secret != "" {
		t.Fatal("credential issuance")
	}
	short := call(nil, "run", []byte(`1`), d.ID, "--idempotency-key", "retry").(automationRun)
	if short.Status != "pending" || short.ID != "r1" || short.Data != nil {
		t.Fatal("wrong short receipt")
	}
	call(nil, "run", nil, d.ID, "--idempotency-key", "retry", "--data", "1")
	hist := call(nil, "history", nil, d.ID, "--after", "r0").(automationHistory)
	if len(hist.Runs) != 1 || hist.Cursor != "r1" || hist.Runs[0].Data != nil {
		t.Fatal("bad history")
	}
	detail := call(nil, "history", nil, d.ID, "r1").(automationRun)
	if detail.Member != string(mgr.Member) || string(detail.Data) != "1" {
		t.Fatal("missing data")
	}
	// Empty JSON values are still data. Only a summary omits the field.
	data := func(v any) string {
		t.Helper()
		r, err := jsonResult(v)
		if err != nil {
			t.Fatal(err)
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(r.Stdout, &row); err != nil {
			t.Fatal(err)
		}
		return string(row["data"])
	}
	if data(short) != "" || data(hist.Runs[0]) != "" {
		t.Fatal("summary contains run data")
	}
	for _, payload := range []string{`{}`, `[]`, `""`, `null`} {
		var stdin []byte
		if payload != `{}` {
			stdin = []byte(payload)
		} // No input defaults to {}.
		run := call(nil, "run", stdin, d.ID).(automationRun)
		if got := data(call(nil, "history", nil, d.ID, run.ID)); got != payload {
			t.Errorf("got data %q, want %q", got, payload)
		}
	}
	call(nil, "disable", nil, d.ID)
	call(nil, "delete", nil, d.ID)
}
