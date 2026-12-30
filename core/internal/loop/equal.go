package loop

import (
	"bytes"
	"encoding/json/jsontext"
	"reflect"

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
