package tools

import (
	"flag"
	"io"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
)

func automationCommands(memberOnly bool) []Command {
	owner, filter := " [--member ID]", " [--event-member ID]"
	scope := "yourself or a member"
	list := "List accessible automations. Use --member self for your own automations."
	events := "--event-member self means the owner."
	if memberOnly {
		owner, filter = "", ""
		scope = "yourself"
		list = "List automations owned by you."
		events = "Event triggers only match your own events."
	}
	const action = "(--wake TEXT | --bash SCRIPT [--timeout DURATION])"
	settings := "[--overlap allow|skip] [--enabled=true|false] [--manual | --at RFC3339 | --in DURATION | --every DURATION | --cron EXPR [--timezone ZONE] | --event TYPE [--event TYPE]..." + filter + " | --webhook github|hmac|bearer] [--webhook-secret-stdin]"
	details := `Choose one trigger. Cron uses five fields and defaults to the project's timezone, falling back to UTC. Intervals start at 1s. Repeat --event for any matching type from tools event types. ` + events + `

--wake sends a notice to the owner. --bash runs with the owner's Machine and permissions, with a 30m default timeout. Use --bash 'bash ~/jobs/check.sh' for a file. Use --stdin with --bash - or --wake - for long input. Script stdin is JSON with automation, run, trigger, time and data. Use tools message send self to wake the model conditionally.

Message rules ignore automatic wakes and outgoing messages from the owner. Scripts ignore their own automation activity. Use a script to detect when you become idle. A wake ignores the owner's working and idle transitions.

A new webhook returns a generated secret once. Redirect the response to a private file to keep it out of Bash output. To provide your own, use --stdin with --webhook-secret-stdin (16–4096 printable ASCII characters without spaces). POST up to 256 KiB of JSON. GitHub uses signed deliveries. Generic HMAC uses X-Webhook-Signature. Bearer uses Authorization. Generic requests can include Idempotency-Key and X-Webhook-Event.`
	return []Command{
		{Path: "automation create", Args: "--name NAME" + owner + " " + action + " " + settings, Stdin: true, Summary: "Create an automation for " + scope + ". Defaults to manual. Recurring schedules skip overlaps, other triggers allow them.", Details: details},
		{Path: "automation list", Args: strings.TrimSpace(owner), Summary: list},
		{Path: "automation get", Args: "ID", Summary: "Inspect a trigger, action and settings."},
		{Path: "automation update", Args: "ID [--name NAME] [" + action + "] " + settings + " [--rotate-secret]", Stdin: true, Summary: "Edit an automation. Use --manual to clear a trigger or --rotate-secret to generate a replacement webhook secret.", Details: details},
		{Path: "automation enable", Args: "ID", Summary: "Resume future runs when the owner is unarchived."},
		{Path: "automation disable", Args: "ID", Summary: "Suspend new runs and skip pending scripts. Dispatched commands can finish."},
		{Path: "automation delete", Args: "ID", Summary: "Remove an automation and its history. Dispatched scripts must finish first."},
		{Path: "automation run", Args: "ID [--data JSON] [--idempotency-key KEY]", Stdin: true, Summary: "Run once and return a run ID. Scripts execute asynchronously.", Details: "Pipe JSON with --stdin or use --data. Reuse the same key and JSON to recover a lost reply. Inspect the result with tools automation history ID RUN_ID."},
		{Path: "automation history", Args: "ID [RUN_ID | [--after RUN_ID] [--limit N]]", Summary: "Show recent runs or one run with trigger data, timing and Machine log path when available.", Details: "Defaults to the latest 20 runs in chronological order. Use --after r0 to start at the beginning or resume after a saved cursor. Maximum 500."},
	}
}

func automationFilter(args []string) (string, error) {
	f := automationFlags()
	member := f.String("member", "", "")
	if f.Parse(args) != nil || f.NArg() != 0 || automationOptions(f)["member"] && !hasText(*member) {
		return "", automations.ErrInvalid
	}
	return *member, nil
}

type automationCLI struct{ origin string }

func automationFlags() *flag.FlagSet {
	f := flag.NewFlagSet("automation", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return f
}

func automationOptions(f *flag.FlagSet) map[string]bool {
	supplied := map[string]bool{}
	f.Visit(func(opt *flag.Flag) { supplied[opt.Name] = true })
	return supplied
}

func hasText(v string) bool { return strings.TrimSpace(v) != "" }

func (s automationCLI) run(a automations.Access, op string, args []string, stdin []byte) (any, error) {
	if stdin != nil && op != "automation create" && op != "automation update" && op != "automation run" {
		return nil, automations.ErrInvalid
	}
	switch op {
	case "automation list":
		member, err := automationFilter(args)
		if err != nil {
			return nil, err
		}
		rows, err := a.List(id.Member(member))
		if err != nil {
			return nil, err
		}
		out := make([]automationView, 0, len(rows))
		for _, row := range rows {
			out = append(out, automationSummary(row))
		}
		return map[string]any{"automations": out}, nil
	case "automation create":
		return s.automationView(editAutomation(a, "", args, stdin))
	}
	if len(args) == 0 || !hasText(args[0]) {
		return nil, automations.ErrInvalid
	}
	key, args := id.Automation(args[0]), args[1:]
	switch op {
	case "automation update":
		return s.automationView(editAutomation(a, key, args, stdin))
	case "automation get":
		if len(args) == 0 {
			return s.automationView(a.Get(key))
		}
	case "automation enable", "automation disable":
		if len(args) == 0 {
			return s.automationView(a.Update(key, automations.Patch{Enabled: new(op == "automation enable")}))
		}
	case "automation delete":
		if len(args) == 0 {
			return map[string]string{"id": string(key)}, a.Delete(key)
		}
	case "automation history":
		return readAutomationHistory(a, key, args)
	case "automation run":
		f := automationFlags()
		requestKey := f.String("idempotency-key", "", "")
		data := f.String("data", "", "")
		if f.Parse(args) != nil || f.NArg() != 0 {
			return nil, automations.ErrInvalid
		}
		set := automationOptions(f)
		if set["idempotency-key"] && *requestKey == "" || set["data"] && (stdin != nil || *data == "") {
			return nil, automations.ErrInvalid
		}
		if set["data"] {
			stdin = []byte(*data)
		}
		run, err := a.Fire(key, automations.Manual{Data: stdin, IdempotencyKey: *requestKey})
		if err != nil {
			return nil, err
		}
		return runView(run), nil
	}
	return nil, automations.ErrInvalid
}

func editAutomation(a automations.Access, key id.Automation, args []string, stdin []byte) (automations.Definition, error) {
	f := automationFlags()
	var member string
	var patch automations.Patch
	if key == "" {
		f.StringVar(&member, "member", "", "")
	} else {
		f.BoolVar(&patch.RotateSecret, "rotate-secret", false, "")
	}
	name := f.String("name", "", "")
	enabled := f.Bool("enabled", true, "")
	overlap := f.String("overlap", "", "")
	var action automations.Action
	f.StringVar(&action.Wake, "wake", "", "")
	f.StringVar(&action.Bash, "bash", "", "")
	timeout := f.Duration("timeout", 0, "")
	var when automations.When
	f.StringVar(&when.Webhook, "webhook", "", "")
	fromStdin := f.Bool("webhook-secret-stdin", false, "")
	manual := f.Bool("manual", false, "")
	at := f.String("at", "", "")
	after := f.Duration("in", 0, "")
	every := f.Duration("every", 0, "")
	f.StringVar(&when.Cron, "cron", "", "")
	f.StringVar(&when.Timezone, "timezone", "", "")
	f.Func("event", "", func(kind string) error {
		if !hasText(kind) {
			return automations.ErrInvalid
		}
		when.Events = append(when.Events, events.Type(kind))
		return nil
	})
	eventMember := f.String("event-member", "", "")
	if f.Parse(args) != nil || f.NArg() != 0 {
		return automations.Definition{}, automations.ErrInvalid
	}
	when.MemberID = id.Member(*eventMember)
	set := automationOptions(f)
	if set["member"] && !hasText(member) || set["overlap"] && *overlap == "" || set["rotate-secret"] && (!patch.RotateSecret || set["webhook-secret-stdin"]) {
		return automations.Definition{}, automations.ErrInvalid
	}
	if set["timeout"] {
		if *timeout < time.Millisecond || *timeout%time.Millisecond != 0 {
			return automations.Definition{}, automations.ErrInvalid
		}
		action.TimeoutMS = timeout.Milliseconds()
	}
	if set["webhook-secret-stdin"] {
		if !*fromStdin || stdin == nil {
			return automations.Definition{}, automations.ErrInvalid
		}
		token := strings.TrimSuffix(strings.TrimSuffix(string(stdin), "\n"), "\r")
		patch.WebhookSecret = &token
		stdin = nil
	}
	for _, name := range []string{"manual", "at", "in", "every", "cron", "event", "webhook"} {
		if set[name] {
			if patch.When != nil || name != "event" && !hasText(f.Lookup(name).Value.String()) {
				return automations.Definition{}, automations.ErrInvalid
			}
			patch.When = &when
		}
	}
	if set["event-member"] && (!set["event"] || !hasText(*eventMember)) {
		return automations.Definition{}, automations.ErrInvalid
	}
	if set["manual"] && !*manual || set["timezone"] && (!set["cron"] || !hasText(when.Timezone)) {
		return automations.Definition{}, automations.ErrInvalid
	}
	if set["at"] {
		t, err := time.Parse(time.RFC3339, *at)
		if err != nil || t.IsZero() {
			return automations.Definition{}, automations.ErrInvalid
		}
		when.At = t
	}
	if set["in"] && (*after <= 0 || *after%time.Millisecond != 0) || set["every"] && (*every <= 0 || *every%time.Millisecond != 0) {
		return automations.Definition{}, automations.ErrInvalid
	}
	when.AfterMS = after.Milliseconds()
	when.EveryMS = every.Milliseconds()
	if set["name"] {
		patch.Name = name
	}
	if set["enabled"] {
		patch.Enabled = enabled
	}
	if set["overlap"] {
		patch.Overlap = overlap
	}
	for k, value := range map[string]*string{"wake": &action.Wake, "bash": &action.Bash} {
		if !set[k] {
			continue
		}
		if patch.Action != nil || *value == "" || *value == "-" && stdin == nil {
			return automations.Definition{}, automations.ErrInvalid
		}
		if stdin != nil {
			if *value != "-" {
				return automations.Definition{}, automations.ErrInvalid
			}
			*value = string(stdin)
			stdin = nil
		}
		patch.Action = &action
	}
	if stdin != nil || patch.Action == nil && set["timeout"] {
		return automations.Definition{}, automations.ErrInvalid
	}
	if key == "" {
		return a.Create(automations.Create{When: when, WebhookSecret: patch.WebhookSecret, MemberID: id.Member(member), Name: *name, Enabled: enabled, Overlap: *overlap, Action: action})
	}
	return a.Update(key, patch)
}
