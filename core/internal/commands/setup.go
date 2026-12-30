package commands

import (
	"context"
	"io"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// RunSetup resumes by the attempt's stable request key. Once Start has
// claimed it, the normal command observer owns the durable result.
func (s *Service) RunSetup(ctx context.Context, m id.Machine, key, script string, timeout time.Duration) (link.Command, error) {
	st, err := s.Start(ctx, Spec{Key: key, Kind: Setup, Machine: m, Script: script, Timeout: timeout}, nil)
	for err == nil && !st.Done() {
		st, err = s.Wait(ctx, st.ID, time.Hour)
	}
	return st.Command, err
}

func (s *Service) SetupLogs(ctx context.Context, c id.Command) (string, error) {
	st, err := s.read(ctx, c)
	if err != nil {
		return "", err
	}
	if st.Kind != Setup {
		return "", problem.Denied
	}
	r, err := s.openSnapshot(ctx, st, link.OutputOptions{Stream: link.Combined})
	if err != nil {
		return "", err
	}
	defer r.Close()
	const limit = 16 << 20
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return "", err
	}
	if len(b) > limit {
		return "", problem.TooLarge.Errorf("setup output exceeds 16 MiB")
	}
	return string(b), nil
}

// Do not expire a setup receipt before the Machine has committed the
// result. The ordinary retention rule applies once the attempt settles.
func (s *Service) pruneSetup(tx *store.Tx, cutoff int64) error {
	rows, err := tx.Query(`SELECT id FROM commands WHERE kind='setup' AND finished>0 AND finished<?`, cutoff)
	if err != nil {
		return err
	}
	defer rows.Close()
	var candidates []id.Command
	for rows.Next() {
		var c id.Command
		if err := rows.Scan(&c); err != nil {
			return err
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range candidates {
		pending, err := s.machines.PendingSetup(tx, c)
		if err != nil {
			return err
		}
		if !pending {
			if _, err := tx.Exec(`DELETE FROM commands WHERE id=?`, c); err != nil {
				return err
			}
		}
	}
	return nil
}
