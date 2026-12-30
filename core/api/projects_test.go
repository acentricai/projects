package api

import (
	"encoding/json/v2"
	"testing"
)

func TestGrantEditRequiresExplicitRules(t *testing.T) {
	for _, data := range []string{`{"grants":{"model":null}}`, `{"before":null}`, `{"grants":{"model":{"speed":"fast"}}}`} {
		if err := json.Unmarshal([]byte(data), new(EditProjectGrants)); err == nil {
			t.Errorf("unexpectedly accepted %s", data)
		}
	}
	var edit EditProjectGrants
	if err := json.Unmarshal([]byte(`{"before":{},"grants":{"model":{}}}`), &edit); err != nil || len(edit.Grants) != 1 || edit.Before == nil {
		t.Fatal("an explicit empty rule should work", err)
	}
}
