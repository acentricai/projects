package hosts

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/acentricai/projects/core/internal/id"

	rm "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/protocol"
)

// A fixed round trip exercises the service user's actual tools executable
// while Core waits for the result. Do not accept shell input on this API.
func (s *Service) Probe(ctx context.Context, host id.Host) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	st, err := s.Status(host)
	if err != nil {
		return err
	}
	if !st.Ready {
		return rm.ErrOffline
	}
	m, err := s.Machine(host)
	if err != nil {
		return err
	}
	cmd, err := m.Exec(ctx, "tools", []string{"ping"}, rm.RunOptions{ID: rm.CommandID(rand.Text()), Wait: 10 * time.Second, Timeout: 8 * time.Second})
	if err != nil {
		return err
	}
	if cmd.State.Done() {
		defer m.ForgetCommand(ctx, cmd.ID)
	}
	result := cmd.Result
	if result == nil || result.ExitCode == nil || *result.ExitCode != 0 || string(result.Tail) != protocol.Pong {
		return rm.ErrUnavailable
	}
	return nil
}
