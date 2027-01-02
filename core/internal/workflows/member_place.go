package workflows

import (
	"crypto/rand"
	"errors"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func CheckPlaces(tx *store.Tx, ms *machines.Service, ids []id.Place) error {
	seen := make(map[id.Place]bool)
	for _, k := range ids {
		if k == "" || seen[k] {
			return problem.Invalid.Errorf("choose each place once")
		}
		seen[k] = true
		c, err := ms.Place(tx, k)
		if err != nil {
			return err
		}
		if c.Machine != "" {
			return problem.Invalid.Errorf("this computer only supplies its existing Machine")
		}
	}
	return nil
}

// Always check in the same transaction as the reservation or action. Grants
// never come from the Manager's assignment and never move existing members.
func MemberPlace(tx *store.Tx, ms *machines.Service, p id.Project, requested id.Place) (id.Place, error) {
	ids, explicit, err := team.MemberPlaces(tx, p)
	if err != nil {
		return "", err
	}
	if !explicit {
		first, err := ms.First(tx)
		if err != nil && !errors.Is(err, problem.NotFound) {
			return "", err
		}
		if requested == "" {
			return first, nil
		}
		ids = []id.Place{first}
	}
	if requested == "" && len(ids) == 1 {
		return ids[0], nil
	}
	if requested == "" && len(ids) > 1 {
		return "", problem.Invalid.Errorf("choose a place for this member")
	}
	if !slices.Contains(ids, requested) {
		return "", problem.Denied.Errorf("the project does not allow this place for members")
	}
	return requested, nil
}

func placement(tx *store.Tx, ms *machines.Service, p id.Project, k id.Place, project, member, size, folder string) (machines.Spec, error) {
	spec := machines.Spec{Place: k, Project: p, Size: size, Folder: folder}
	var computer bool
	if k != "" {
		c, err := ms.Place(tx, k)
		if err != nil {
			return spec, err
		}
		computer = c.Kind == "computer"
	}
	if !computer {
		if folder != "" {
			return spec, problem.Invalid.Errorf("only a computer can use a folder")
		}
		return spec, nil
	}
	if size != "" {
		return spec, problem.Invalid.Errorf("a computer does not take a sandbox size")
	}
	if folder == "" {
		// A rename never moves an assigned folder. The suffixes distinguish
		// projects and members even if the owner gave them identical names.
		spec.Folder = folderPart(project) + "-" + string(p) + "/" + folderPart(member) + "-" + strings.ToLower(rand.Text()[:8])
	} else if strings.ContainsRune(folder, 0) || path.Clean(folder) != folder || folder == "." || folder == ".." || strings.HasPrefix(folder, "../") || strings.HasPrefix(folder, "~/") {
		return spec, problem.Invalid.Errorf("use a relative folder under Acentric or an absolute path")
	}
	return spec, nil
}
func folderPart(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if b.Len() >= 72 {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

type VisiblePlace struct {
	places.Connection
	ForMembers, YouWorkHere, CoreRunsHere bool
}

// The Manager can see where it works even when it may not put a member
// there. A place of another project and its account owner are not metadata.
func VisiblePlaces(tx *store.Tx, ms *machines.Service, who team.Subject) ([]VisiblePlace, error) {
	if who.Role != team.Manager {
		return nil, problem.Denied
	}
	current, err := machines.ProvisionStatus(tx, who.Machine)
	if err != nil {
		return nil, err
	}
	grants, explicit, err := team.MemberPlaces(tx, who.Project)
	if err != nil {
		return nil, err
	}
	if !explicit {
		connected, err := ms.Connected(tx)
		if err != nil {
			return nil, err
		}
		if connected {
			p, err := ms.First(tx)
			if err != nil {
				return nil, err
			}
			grants = []id.Place{p}
		}
	}
	ids := slices.Clone(grants)
	if !slices.Contains(ids, current.Place) {
		ids = append(ids, current.Place)
	}
	out := make([]VisiblePlace, 0, len(ids))
	for _, p := range ids {
		c, err := ms.Place(tx, p)
		if err != nil {
			return nil, err
		}
		out = append(out, VisiblePlace{Connection: c, ForMembers: slices.Contains(grants, p), YouWorkHere: p == current.Place, CoreRunsHere: c.Local})
	}
	return out, nil
}

func (s Places) Environment(tx *store.Tx, who team.Subject) (bool, []team.PlaceSummary, error) {
	if who.Role != team.Manager {
		st, err := machines.ProvisionStatus(tx, who.Machine)
		if err != nil {
			return false, nil, err
		}
		c, err := s.Registry.Get(tx, st.Place)
		return c.Kind == "sandbox", nil, err
	}
	list, err := VisiblePlaces(tx, s.Machines, who)
	if err != nil {
		return false, nil, err
	}
	var sandbox bool
	out := make([]team.PlaceSummary, 0, len(list))
	for _, v := range list {
		row := team.PlaceSummary{ID: v.ID, Name: v.Name, Kind: v.Kind, ForMembers: v.ForMembers, YouWorkHere: v.YouWorkHere, CoreRunsHere: v.CoreRunsHere}
		if v.YouWorkHere {
			sandbox = v.Kind == "sandbox"
		}
		if hw := v.Computer; hw != nil {
			row.System = hw.System
			row.Cores = hw.Cores
			row.Memory = hw.Memory
		}
		out = append(out, row)
	}
	return sandbox, out, nil
}
