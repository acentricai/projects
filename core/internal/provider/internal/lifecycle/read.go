package lifecycle

import (
	"context"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/catalog"
	"github.com/acentricai/projects/core/internal/provider/internal/limits"
)

// Metadata reads share native work without reserving a session or run slot.
// A cancelled waiter cannot cancel another waiter's read.
type read struct {
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	value   any
	err     error
}

func Account(ctx context.Context, m *Manager, fn func(context.Context) (provider.Account, error)) (provider.Account, error) {
	return metadata(ctx, m, "account", fn)
}

func Models(ctx context.Context, m *Manager, fn func(context.Context) (provider.Catalog, error)) (provider.Catalog, error) {
	c, err := metadata(ctx, m, "models", fn)
	return catalog.Clone(c), err
}

func Limits(ctx context.Context, m *Manager, fn func(context.Context) (provider.Limits, error)) (provider.Limits, error) {
	l, err := metadata(ctx, m, "limits", fn)
	return limits.Clone(l), err
}

// Selection returns an internal read-only view for provider validation.
func Selection(ctx context.Context, m *Manager, id string, fn func(context.Context) (provider.Model, error)) (provider.Model, error) {
	return metadata(ctx, m, "selection:"+id, fn)
}

func metadata[T any](ctx context.Context, m *Manager, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return zero, provider.ErrClosed
	}
	if m.reads == nil {
		m.reads = make(map[string]*read)
	}
	r := m.reads[key]
	if r == nil {
		life, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		r = &read{done: make(chan struct{}), cancel: cancel}
		m.reads[key] = r
		m.wg.Go(func() {
			defer cancel()
			r.value, r.err = fn(life)
			if life.Err() != nil {
				r.err = life.Err()
			}
			m.mu.Lock()
			if m.reads[key] == r {
				delete(m.reads, key)
			}
			close(r.done)
			m.mu.Unlock()
		})
	}
	r.waiters++
	m.mu.Unlock()
	select {
	case <-r.done:
		if r.err != nil {
			return zero, r.err
		}
		return r.value.(T), nil
	case <-ctx.Done():
		m.mu.Lock()
		r.waiters--
		if r.waiters == 0 && m.reads[key] == r {
			delete(m.reads, key)
			r.cancel()
		}
		m.mu.Unlock()
		return zero, ctx.Err()
	}
}
