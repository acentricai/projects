package loop

import (
	"bytes"
	"encoding/json/jsontext"
	"maps"
	"reflect"
	"slices"

	"github.com/acentricai/projects/core/internal/provider"
)

// Storage compacts raw JSON and escapes characters such as &. A provider can
// also return object fields in another order. Format copies, reject ambiguous
// objects (duplicate names), and leave numbers exact: Canonicalize uses float64.
func sameObject(a, b []byte) bool {
	x, y := jsontext.Value(a).Clone(), jsontext.Value(b).Clone()
	order := jsontext.ReorderRawObjects(true)
	return x.Kind() == '{' && y.Kind() == '{' && x.Format(order) == nil && y.Format(order) == nil && bytes.Equal(x, y)
}

func sameItem(a, b provider.Item) bool {
	x, ok := a.(provider.ToolCall)
	if !ok {
		return reflect.DeepEqual(a, b)
	}
	y, ok := b.(provider.ToolCall)
	return ok && x.ID == y.ID && x.Name == y.Name && sameObject(x.Arguments, y.Arguments)
}

func sameTool(a, b provider.Tool) bool {
	return a.Name == b.Name && a.Description == b.Description && sameObject(a.InputSchema, b.InputSchema)
}

// matches compares live events to the provider's completed history. Codex
// groups calls with their results; Claude groups the calls of one response.
// Neither order is authoritative. The messages (including steers) must be
// identical in order, and each call must precede its own result on both sides.
func matches(events []provider.Event, items []provider.Item) bool {
	if len(items) == 0 {
		return false
	}
	if _, ok := items[0].(provider.UserMessage); !ok {
		return false
	}
	if len(events) == len(items)-1 {
		items = items[:len(events)] // review has verified the missing final answer.
	}
	if len(events) != len(items) {
		return false
	}
	live, native := newProjection(), newProjection()
	for i, event := range events {
		if !live.add(event.Item) || !native.add(items[i]) {
			return false
		}
	}
	return len(live.calls) == len(live.results) && slices.EqualFunc(live.messages, native.messages, sameItem) &&
		maps.EqualFunc(live.calls, native.calls, sameItem) && maps.EqualFunc(live.results, native.results, sameItem)
}

type projection struct {
	messages       []provider.Item
	calls, results map[string]provider.Item
}

func newProjection() projection {
	return projection{calls: make(map[string]provider.Item), results: make(map[string]provider.Item)}
}

func (p *projection) add(item provider.Item) bool {
	switch v := item.(type) {
	case provider.ToolCall:
		if v.ID == "" || p.calls[v.ID] != nil {
			return false
		}
		p.calls[v.ID] = v
	case provider.ToolFinished:
		if p.calls[v.CallID] == nil || p.results[v.CallID] != nil {
			return false
		}
		p.results[v.CallID] = v
	case provider.UserMessage, provider.SteerMessage, provider.AssistantMessage:
		p.messages = append(p.messages, item)
	default:
		return false
	}
	return true
}
