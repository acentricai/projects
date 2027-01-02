package team

import (
	"strings"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// ProjectEdit never updates an existing reservation, grant or assignment.
// A nil field preserves the current value; an empty script clears it.
type ProjectEdit struct {
	Places         *[]id.Place
	Place          id.Place
	Name, Timezone *string
	Size, Script   *string
	Description    *string
	Avatar         *Avatar
}

func (e ProjectEdit) validate() error {
	if e == (ProjectEdit{}) {
		return problem.Invalid.Errorf("choose a setting to change")
	}
	if e.Name != nil && !validName(*e.Name) {
		return errName
	}
	if e.Size != nil && e.Place == "" {
		switch *e.Size {
		case "small", "default", "large", "xlarge":
		default:
			return problem.Invalid.Errorf("unknown sandbox size")
		}
	}
	if e.Description != nil && (!validText(*e.Description) || len(*e.Description) > 64<<10) {
		return problem.Invalid.Errorf("expected up to 64 KiB of Markdown without NUL")
	}
	if e.Script != nil && (!validText(*e.Script) || len(*e.Script) > 1<<20) {
		return problem.Invalid.Errorf("expected up to 1 MiB of UTF-8 Bash without NUL")
	}
	return nil
}

// EditProject compares the revision the caller saw. A stale write returns the
// current summary and false, without touching the project or emitting a change.
func (s *Service) EditProject(tx *store.Tx, key id.Project, revision int64, e ProjectEdit) (Project, bool, error) {
	if err := e.validate(); err != nil {
		return Project{}, false, err
	}
	if e.Name != nil {
		e.Name = new(strings.TrimSpace(*e.Name))
	}
	if e.Timezone != nil {
		zone, err := projectZone(tx, *e.Timezone)
		if err != nil {
			return Project{}, false, err
		}
		e.Timezone = &zone
	}
	var a Avatar
	if e.Avatar != nil {
		a = *e.Avatar
	}
	size := e.Size
	if e.Place != "" {
		size = nil
	}
	r, err := tx.Exec(`UPDATE projects SET name=coalesce(?,name), timezone=coalesce(?,timezone),
 size=coalesce(?,size), setup=coalesce(?,setup), description=coalesce(?,description),
 gradient=iif(?6,?7,gradient), avatar=iif(?6,?8,avatar), picture=iif(?6,?9,picture),
 settings_revision=settings_revision+1 WHERE id=?10 AND settings_revision=?11`,
		e.Name, e.Timezone, size, e.Script, e.Description, e.Avatar != nil, a.Gradient, a.Version, a.PNG, key, revision)
	if err != nil {
		return Project{}, false, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return Project{}, false, err
	}
	if n != 0 {
		if e.Places != nil {
			if err := setPlaces(tx, key, *e.Places); err != nil {
				return Project{}, false, err
			}
		}
		if e.Place != "" && e.Size != nil {
			if _, err := tx.Exec(`INSERT INTO project_places(project,place,size) VALUES(?,?,?) ON CONFLICT(project,place) DO UPDATE SET size=excluded.size`, key, e.Place, *e.Size); err != nil {
				return Project{}, false, err
			}
		}
		if err = s.log.Touch(tx, events.Project, string(key)); err != nil {
			return Project{}, false, err
		}
	}
	p, err := ProjectByID(tx, key)
	return p, n != 0, err
}
