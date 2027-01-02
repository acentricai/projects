package accounts

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/internal/runtimes"
)

// programs only describes locations. Startup, opening an existing profile and
// checking an account must not start a download or require network access.
type programs struct {
	root string
	pins map[string]runtimes.Program
}

func nativePrograms(root string) (*programs, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	pins, err := provider.ProgramsFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	return &programs{root, pins}, nil
}

func (p *programs) binary(name string) string {
	pin := p.pins[name]
	return filepath.Join(pin.Dir(p.root), pin.Entry)
}

// Prepare before creating a profile. Failed or cancelled downloads leave no
// account for recovery to mistake for an interrupted sign-in.
func (s *Service) download(ctx context.Context, t *attempt) error {
	p := s.programs
	if p == nil {
		return nil
	}
	names := []string{t.view.Provider}
	if t.view.Provider == "claude" {
		names = []string{"node", "claude"}
	}
	var total, done int64
	var missing []runtimes.Program
	for _, name := range names {
		pin := p.pins[name]
		if !pin.Installed(p.root) {
			missing = append(missing, pin)
			total += pin.Size()
		}
	}
	if total == 0 {
		return ctx.Err()
	}
	var last time.Time
	update := func(n, size int64) {
		s.mu.Lock()
		t.view.Downloaded = n
		t.view.DownloadSize = size
		s.mu.Unlock()
		// Reads after a reload get the exact byte count. Coalesce only events.
		if n == 0 || n == size || time.Since(last) >= 250*time.Millisecond {
			s.touchLogin()
			last = time.Now()
		}
	}
	update(0, total)
	for _, pin := range missing {
		err := pin.Ensure(ctx, p.root, func(n int64) { update(done+n, total) })
		if err != nil {
			return err
		}
		done += pin.Size()
	}
	update(0, 0)
	return ctx.Err()
}

func downloadProblem(err error) string {
	var dns *net.DNSError
	switch {
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return "download_space"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH), errors.As(err, &dns):
		return "download_offline"
	default:
		return "download_failed"
	}
}
