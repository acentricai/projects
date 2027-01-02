package devices

import (
	"os"
	"testing"

	"github.com/acentricai/projects/gateway/internal/state"
)

func benchDevices(b *testing.B) (*Devices, Device, string) {
	b.Helper()
	dir := b.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		b.Fatal(err)
	}
	st, err := state.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := st.Close(); err != nil {
			b.Fatal(err)
		}
	})
	d := New(st.DB)
	b.Cleanup(func() { _ = d.Close() })
	key, err := d.NewKey("")
	if err != nil {
		b.Fatal(err)
	}
	dev, token, err := d.Pair(key.Key, "Laptop")
	if err != nil {
		b.Fatal(err)
	}
	return d, dev, token
}

func BenchmarkEnter(b *testing.B) {
	d, _, token := benchDevices(b)
	ctx := b.Context()
	b.ResetTimer()
	for b.Loop() {
		s, err := d.Enter(ctx, token)
		if err != nil {
			b.Fatal(err)
		}
		s.Leave()
	}
}

func BenchmarkEnterDevice(b *testing.B) {
	d, dev, _ := benchDevices(b)
	ctx := b.Context()
	b.ResetTimer()
	for b.Loop() {
		s, err := d.EnterDevice(ctx, dev.ID)
		if err != nil {
			b.Fatal(err)
		}
		s.Leave()
	}
}
