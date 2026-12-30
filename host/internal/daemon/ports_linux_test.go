package daemon

import (
	"net/netip"
	"strings"
	"testing"
)

func TestPortProcListeners(t *testing.T) {
	table := strings.NewReader(`sl local_address rem_address st
1: 00000000:1F90 0 0A 0 0 0 1000 0 987
2: 00000000:1F91 0 01 0 0 0 1000 0 988
3: 00000000:FFFFF 0 0A 0 0 0 1000 0 989
4: nothex00:1F90 0 0A 0 0 0 1000 0 990
`)
	sockets := make(map[string]int)
	got, err := readTCPTable(t.Context(), table, nil, sockets)
	check(t, err)
	i, ok := sockets["socket:[987]"]
	if len(got) != 1 || got[0].Number != 8080 || got[0].Address != netip.IPv4Unspecified() || len(sockets) != 1 || !ok || i != 0 {
		t.Fatalf("procfs listeners: %+v sockets: %v", got, sockets)
	}
}
