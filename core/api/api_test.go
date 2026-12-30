package api

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestRoutes(t *testing.T) {
	if err := Check(Routes); err != nil {
		t.Fatal(err)
	}
}

// Opening a route to browsers must be visible in the diff of testdata/browser-routes.txt.
func TestBrowserRoutes(t *testing.T) {
	var got []string
	for _, r := range Routes {
		if r.For == Browser {
			got = append(got, r.Pattern())
		}
	}
	slices.Sort(got)
	want, err := os.ReadFile("testdata/browser-routes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if have := strings.Join(got, "\n") + "\n"; have != string(want) {
		t.Fatalf("browsers can call other routes than testdata/browser-routes.txt lists. Now:\n%s", have)
	}
}

func TestCheckRejects(t *testing.T) {
	for why, r := range map[string]Route{
		"has no audience":     {Method: "GET", Path: "/v1/x"},
		"unknown audience":    {Method: "GET", Path: "/v1/x", For: "everyone"},
		"unknown method":      {Method: "get", Path: "/v1/x", For: Operator},
		"not under /v1/":      {Method: "GET", Path: "/x", For: Operator},
		"neither a key nor":   {Method: "GET", Path: "/v1/x", For: Operator, Key: true},
		"both a response and": {Method: "GET", Path: "/v1/x", For: Operator, Response: Status{}, Events: Change{}},
	} {
		if err := Check([]Route{r}); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", why, err)
		}
	}
	good := Route{Method: "POST", Path: "/v1/x", For: Front, Key: true}
	if err := Check([]Route{good}); err != nil {
		t.Error(err)
	}
	if err := Check([]Route{good, good}); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Error(err)
	}
}
