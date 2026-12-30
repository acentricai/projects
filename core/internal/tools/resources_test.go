package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/core/internal/team"
)

func TestResourceManagedDetail(t *testing.T) {
	// The manager must see token presence even when false, but only on a
	// manager registration. Never send nested policy or raw endpoint fields.
	v := resources.Resource{Spec: resources.Spec{Name: "files", Endpoint: resources.Endpoint{URL: "https://example.org"}}, Policy: &resources.Policy{ManagedBy: team.Manager, Manager: resources.Rights{Delegate: true}}}
	read := func() map[string]any {
		t.Helper()
		out, err := jsonResult(resourceView(v))
		var detail map[string]any
		if err != nil || json.Unmarshal(out.Stdout, &detail) != nil {
			t.Fatal("bad detail", err)
		}
		return detail
	}
	detail := read()
	if detail["url"] != v.Endpoint.URL || detail["has_bearer_token"] != false || detail["can_use"] != false || detail["can_delegate"] != true {
		t.Fatal("missing permission or presence flag")
	}
	v.Policy.ManagedBy = team.Human
	v.HasBearerToken = true
	detail = read()
	for k := range detail {
		if strings.Contains(k, "token") || k == "url" || k == "endpoint" || k == "policy" {
			t.Fatal("private settings sent to manager")
		}
	}
}
