package antigravity

import (
	"net"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

// Track the actual listeners. Dialing their former ports after shutdown
// can reach an unrelated server that has since claimed the same address.
type trackedListener struct {
	net.Listener
	closed *atomic.Int32
}

func (l trackedListener) Close() error {
	err := l.Listener.Close()
	if err == nil {
		l.closed.Add(1)
	}
	return err
}

func TestStressAntigravity(t *testing.T) {
	p := fixtureWithRuntime(t, provider.RuntimeOptions{MaxConcurrentRuns: 3})()
	worker := p.Provider.(*Provider)
	listen := worker.listen
	var opened, closed atomic.Int32
	worker.listen = func(network, address string) (net.Listener, error) {
		ln, err := listen(network, address)
		if err != nil {
			return nil, err
		}
		opened.Add(1)
		return trackedListener{ln, &closed}, nil
	}
	adaptertest.Stress(t, p, fixtureRequest("run"))
	if opened.Load() != 12 || closed.Load() != 12 {
		t.Fatalf("MCP listeners: opened %d, closed %d; want 12 of each", opened.Load(), closed.Load())
	}
}
