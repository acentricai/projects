package test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// The Manager and the browser edit the same revisioned draft. No Boat
// account is needed: updating a script must not allocate a builder.
func TestProjectTemplate(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	const edit = `set -e
view=$(tools project template get)
[[ "$view" == *'echo from browser'* && "$view" != *'"logs"'* && "$view" != *'"token"'* ]]
if tools project template update; then exit 1; fi
: | tools --stdin project template update
printf 'echo from Manager' | tools --stdin project template update
tools project template logs
echo draft-written`
	l.script(t, fmt.Sprintf(`[{"when":"edit","steps":[{"calls":[{"id":"shell","name":"bash","arguments":{"command":%q,"timeout":12,"wait":10}}]},{"finish":"Done"}]}]`, edit))
	path := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(path, "/members/")
	url := project + "/template"
	read := func() api.ProjectTemplate {
		t.Helper()
		var v api.ProjectTemplate
		check(t, l.request(t, "GET", url, "", nil, &v))
		return v
	}
	first := read()
	if first.State != "idle" || first.Active || first.Changed {
		t.Fatal(first)
	}
	script := "echo from browser"
	in := api.EditTemplate{Action: "update", Revision: first.Revision, Script: &script}
	var edited api.ProjectTemplate
	check(t, l.request(t, "POST", url, "draft", in, &edited))
	if !edited.Changed || edited.Active || edited.Busy {
		t.Fatal(edited)
	}
	l.send(t, path, "edit", "edit")
	l.waitFor(t, path, "committed", "draft-written")
	v := read()
	if v.Script != "echo from Manager" || v.Revision != edited.Revision+2 || !v.Changed || v.Busy {
		t.Fatal(v)
	}
	var replay api.ProjectTemplate
	check(t, l.request(t, "POST", url, "draft", in, &replay))
	if replay != v {
		t.Fatal("lost reply overwrote a newer draft")
	}
	if err := l.request(t, "POST", url, "stale", in, nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatal("stale update", err)
	}
	check(t, l.request(t, "POST", url, "clear", api.EditTemplate{Action: "clear", Revision: v.Revision}, nil))
	if v := read(); v.Script != "" || v.Changed || v.Busy {
		t.Fatal("draft not cleared")
	}
}
