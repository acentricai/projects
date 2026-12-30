package app

import (
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"testing"
	"time"
)

func TestRaw(t *testing.T) {
	db := storetest.Open(t)
	if err := db.Write(t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(`CREATE TABLE benchraw (x INTEGER)`); return err }); err != nil {
		t.Fatal(err)
	}
	for _, insert := range []bool{false, true} {
		start := time.Now()
		const n = 4000
		for range n {
			if err := db.Write(t.Context(), func(tx *store.Tx) error {
				if !insert {
					return nil
				}
				_, err := tx.Exec(`INSERT INTO benchraw VALUES (1)`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("insert=%v %0.0f tx/s", insert, n/time.Since(start).Seconds())
	}
}
