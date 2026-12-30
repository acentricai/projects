package provider_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func ExampleEvent() {
	event := provider.Event{RunID: "attempt-1", Sequence: 2, Item: provider.ToolCall{
		ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"order":42}`),
	}}
	data, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(data))
	var saved provider.Event
	if err := json.Unmarshal(data, &saved); err != nil {
		panic(err)
	}
	if call, ok := saved.Item.(provider.ToolCall); ok {
		fmt.Println(call.Name, string(call.Arguments))
	}
	// Output:
	// {"runId":"attempt-1","sequence":2,"kind":"tool_call","item":{"id":"call-1","name":"lookup","arguments":{"order":42}}}
	// lookup {"order":42}
}

func TestEventRoundTrip(t *testing.T) {
	items := []provider.Item{
		provider.UserMessage{Text: "hello"},
		provider.AssistantMessage{Text: "checking"},
		provider.ToolCall{ID: "x", Name: "tool", Arguments: json.RawMessage(`{"number":9007199254740993}`)},
		provider.ToolFinished{CallID: "x", Result: provider.ToolResult{Text: "denied", IsError: true}},
		provider.ToolFinished{CallID: "y", Result: provider.ToolResult{}},
		provider.SteerMessage{MessageID: "m", Text: "change direction"},
	}
	kinds := []provider.EventKind{"user_message", "assistant_message", "tool_call", "tool_finished", "tool_finished", "steer_message"}
	for i, item := range items {
		want := provider.Event{RunID: "run", Sequence: uint64(i), Item: item}
		data, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var got provider.Event
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Kind() != kinds[i] || !reflect.DeepEqual(got, want) {
			t.Fatal(string(data), got)
		}
	}
}

func TestRejectMalformedEvent(t *testing.T) {
	for _, data := range []string{
		`{}`, `null`,
		`{"runId":"r","sequence":1,"kind":"steer_message","item":{"text":"hi"}}`,
		`{"runId":"r","sequence":0,"kind":"steer_message","item":{"text":"hi","messageId":"m"}}`,
		`{"runId":"r","sequence":1,"kind":"unknown","item":{"text":"hi"}}`,
		`{"runId":"r","sequence":0,"kind":"assistant_message","item":{"text":"hi"}}`,
		`{"runId":"r","sequence":1,"kind":"user_message","item":{"text":"hi"}}`,
		`{"runId":"r","sequence":1,"kind":"tool_call","item":{"id":"a","name":"x","arguments":[]}}`,
		`{"runId":"r","sequence":1,"kind":"tool_finished","item":{"callId":"a"}}`,
		`{"runId":"r","sequence":1,"kind":"tool_finished","item":{"callId":"a","result":{"text":"ok"}}}`,
		`{"runId":"r","sequence":1,"kind":"tool_finished","item":{"callId":"a","imageDigest":"invalid","result":{"text":"","isError":false}}}`,
		`{"runId":"r","sequence":1,"kind":"tool_finished","item":{"callId":"a","result":{"text":"","isError":false,"images":[{}]}}}`,
		`{"runId":"r","kind":"user_message","item":{"text":"hi"}}`,
		`{"sequence":1,"kind":"assistant_message","item":{"text":"hi"}}`,
	} {
		before := provider.Event{RunID: "r", Sequence: 1, Item: provider.AssistantMessage{Text: "saved"}}
		e := before
		if json.Unmarshal([]byte(data), &e) == nil || e != before {
			t.Fatal(data)
		}
	}
	if _, err := json.Marshal(provider.Event{}); err == nil {
		t.Fatal("encoded empty event")
	}
}
