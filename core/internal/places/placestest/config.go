package placestest

import (
	"crypto/sha256"
	"fmt"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
)

// Config is a local registry with distinct account identities for tests.
func Config() *places.Registry {
	return &places.Registry{Provider: "test", Name: "Test", Sizes: []string{"small", "default", "large", "xlarge"}, Open: func(key string) places.Service {
		s := NewSandboxes()
		s.info.Owner = fmt.Sprintf("owner-%x", sha256.Sum256([]byte(key)))
		return s
	}, Enrollment: "personal", Enrolled: func(id.Machine, id.Host) places.Service {
		// An enrolled computer does not offer a remote restart.
		return struct{ places.Service }{NewComputer()}
	}}
}
