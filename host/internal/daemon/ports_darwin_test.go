package daemon

import (
	"net/netip"
	"slices"
	"testing"

	m "github.com/acentricai/projects/internal/link"
)

func TestPortLsofFields(t *testing.T) {
	data := []byte("p123\ncdev server\ntIPv4\nn*:3000\ntIPv6\nn*:3001\np456\ntIPv6\nn[::1]:4000\nninvalid\n")
	got, err := parseListeners(data)
	check(t, err)
	want := []m.Port{
		{Number: 3000, Address: netip.IPv4Unspecified(), Process: "dev server", PID: 123},
		{Number: 3001, Address: netip.IPv6Unspecified(), Process: "dev server", PID: 123},
		{Number: 4000, Address: netip.IPv6Loopback(), PID: 456},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("lsof listeners: %+v", got)
	}
}
