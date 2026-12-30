package daemon

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

func listeningPorts(ctx context.Context) ([]machines.Port, error) {
	var ports []machines.Port
	sockets := make(map[string]int)
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		file, err := os.Open(path)
		if err != nil {
			if path == "/proc/net/tcp6" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		ports, err = readTCPTable(ctx, file, ports, sockets)
		file.Close()
		if err != nil {
			return nil, err
		}
	}
	findOwners(ctx, ports, sockets)
	return ports, ctx.Err()
}

func readTCPTable(ctx context.Context, r io.Reader, ports []machines.Port, sockets map[string]int) ([]machines.Port, error) {
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// local_address, TCP state (0A = LISTEN) and socket inode.
		fields := strings.Fields(scan.Text())
		if len(fields) < 10 || fields[3] != "0A" {
			continue
		}
		ip, number, ok := strings.Cut(fields[1], ":")
		if !ok || (len(ip) != 8 && len(ip) != 32) {
			continue
		}
		port, err := strconv.ParseUint(number, 16, 16)
		if err != nil || port == 0 {
			continue
		}
		raw, err := hex.DecodeString(ip)
		if err != nil {
			continue
		}
		// procfs prints each 32-bit word in host byte order.
		for i := 0; i < len(raw); i += 4 {
			binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(raw[i:]))
		}
		addr, _ := netip.AddrFromSlice(raw)
		sockets["socket:["+fields[9]+"]"] = len(ports)
		ports = append(ports, machines.Port{Number: uint16(port), Address: addr})
	}
	return ports, scan.Err()
}

// Owner information is best effort. Restricted /proc mounts, process exits
// and large descriptor tables must not prevent returning the socket list.
func findOwners(ctx context.Context, ports []machines.Port, sockets map[string]int) {
	if len(sockets) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	procs, _ := os.ReadDir("/proc")
	for _, proc := range procs {
		if len(sockets) == 0 || ctx.Err() != nil {
			return
		}
		pid, err := strconv.Atoi(proc.Name())
		if err != nil {
			continue
		}
		root := "/proc/" + proc.Name()
		fds, err := os.Open(root + "/fd")
		if err != nil {
			continue
		}
		for len(sockets) > 0 && ctx.Err() == nil {
			names, err := fds.Readdirnames(64)
			for _, name := range names {
				target, _ := os.Readlink(root + "/fd/" + name)
				if i, ok := sockets[target]; ok {
					comm, _ := os.ReadFile(root + "/comm")
					ports[i].Process = strings.TrimSpace(string(comm))
					ports[i].PID = pid
					delete(sockets, target)
				}
			}
			if err != nil {
				break
			}
		}
		fds.Close()
	}
}
