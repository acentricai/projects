package accounts

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestCatalogRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, k, p := modelService(t)
		read := func(want string) {
			t.Helper()
			c, err := s.Catalog(t.Context(), k)
			check(t, err)
			if got := c.All(); len(got) == 0 || got[0].ID != want {
				t.Fatal("catalog", got)
			}
		}
		read("main")
		next := s.log.Next()
		for range 4 {
			time.Sleep(time.Minute)
			read("main")
		}
		if p.reads.Load() != 1 {
			t.Fatal("picker reread contacted provider")
		}
		time.Sleep(time.Minute)
		read("main")
		synctest.Wait()
		select {
		case <-next:
			t.Fatal("unchanged catalog woke readers")
		default:
		}
		p.rows = provider.Catalog{{Provider: "test", ID: "replacement"}}
		time.Sleep(6 * time.Minute)
		read("main")
		synctest.Wait()
		select {
		case <-next:
		default:
			t.Fatal("updated catalog didn't wake readers")
		}
		read("replacement")
		if p.reads.Load() != 3 {
			t.Fatal("unexpected refresh count")
		}
	})
}
