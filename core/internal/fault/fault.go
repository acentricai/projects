package fault

import "github.com/acentricai/projects/core/internal/fault/internal/hook"

// Point marks a place where a crash is interesting: before and after a commit,
// and before and after a call outside Core. Name it module/operation/place,
// such as "commands/start/after-claim".
func Point(name string) {
	if f := hook.Armed.Load(); f != nil {
		(*f)(name)
	}
}
