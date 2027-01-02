package machines

import (
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/store"
)

func (s *Service) usePlace(t *testing.T, service places.Service) id.Place {
	t.Helper()
	s.registry.Open = func(string) places.Service { return service }
	var p id.Place
	if err := s.db.Write(t.Context(), func(tx *store.Tx) error {
		if err := s.registry.Bootstrap(tx, "test"); err != nil {
			return err
		}
		var err error
		p, err = s.defaultPlace(tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return p
}
