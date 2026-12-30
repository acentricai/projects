package tools

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/team"
)

func TestMessageArguments(t *testing.T) {
	d, ok := parseSend(Call{Args: []string{"human", "--attach", "~/a", "--reply-to", "m4", "--attach", "/b c", "--idempotency-key", "once", "Hi"}})
	if !ok || d.To != "human" || d.Content != "Hi" || d.ReplyTo != "m4" || d.Key != "cli:once" || !slices.Equal(d.Attachments, []string{"~/a", "/b c"}) {
		t.Fatal(d, ok)
	}
	piped, ok := parseSend(Call{Args: []string{"human"}, Stdin: []byte("Hi\n")})
	other, _ := parseSend(Call{Args: []string{"human"}, Stdin: []byte("Hi\n")})
	if !ok || piped.Content != "Hi\n" || piped.Key == other.Key {
		t.Fatal(piped, other)
	}
	for _, c := range []Call{
		{}, {Args: []string{"human"}}, {Args: []string{"human", "a", "b"}}, {Args: []string{"human", "a"}, Stdin: []byte("b")},
		{Args: []string{"human", "--attach", " ", "a"}}, {Args: []string{"human", "--reply-to", "", "a"}},
		{Args: []string{"human", "--idempotency-key", " ", "a"}}, {Args: []string{"human", "--idempotency-key", strings.Repeat("k", 257), "a"}},
		{Args: []string{"human", "--direct", "a"}},
	} {
		if d, ok := parseSend(c); ok {
			t.Error(c.Args, d)
		}
	}

	for args, want := range map[string]messages.Filter{
		"":                         {Limit: 20, Newest: true},
		"--after m7":               {Limit: 20, After: 7},
		"--after m7 --last 20":     {Limit: 20, After: 7, Newest: true},
		"--with a --from b --to c": {Limit: 20, With: "a", From: "b", To: "c", Newest: true},
		"--full --last 1000":       {Limit: 1000, Full: true, Newest: true},
	} {
		if f, ok := parseList(strings.Fields(args)); !ok || f != want {
			t.Error(args, f, ok)
		}
	}
	for _, args := range [][]string{
		{"--last", "0"}, {"--last", "1001"}, {"--limit", "3"}, {"--after", "1"}, {"--after", "m0"}, {"--after", "m01"},
		{"--after", "m9223372036854775808"}, {"--after", ""}, {"--with", " "}, {"--from", ""}, {"--to", ""}, {"--full", "extra"},
	} {
		if f, ok := parseList(args); ok {
			t.Error(args, f)
		}
	}
}

// Readers see the names that they use, and paths only on their own Machine.
func TestMessageEntry(t *testing.T) {
	member := team.Subject{Role: team.Member, Member: "mb-a", Agent: "ag-a"}
	child := team.Subject{Role: team.Subagent, Member: "mb-a", Agent: "ag-b", Name: "scout"}
	files := []messages.Attachment{{Name: "a.txt", Kind: messages.File, Size: 3}}
	m := messages.Message{Number: 5, ID: id.New[id.Message](), From: member.Address(), To: child.Address(), Delivery: team.Direct, Content: "Look", ReplyTo: 3,
		At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Attachments: files}
	show := func(who team.Subject, full bool) map[string]any {
		data, err := json.Marshal(entry(m, who, full))
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	base := map[string]any{"id": "m5", "from": "parent", "to": "ag-b", "time": "2026-01-02 03:04 UTC", "reply_to": "m3"}
	with := func(more map[string]any) map[string]any {
		all := map[string]any{}
		for _, m := range []map[string]any{base, more} {
			for k, v := range m {
				all[k] = v
			}
		}
		return all
	}
	file := map[string]any{"name": "a.txt", "size": 3.0, "kind": "file"}
	if got, want := show(member, true), with(map[string]any{"from": "mb-a", "content": "Look", "attachments": []any{file}}); !reflect.DeepEqual(got, want) {
		t.Fatal(got, want)
	}
	if got, want := show(child, false), with(map[string]any{"preview": "Look", "attachments": 1.0}); !reflect.DeepEqual(got, want) {
		t.Fatal(got, want)
	}
	file["path"] = m.Paths()[0]
	if got, want := show(child, true), with(map[string]any{"content": "Look", "attachments": []any{file}}); !reflect.DeepEqual(got, want) {
		t.Fatal(got, want)
	}
}
