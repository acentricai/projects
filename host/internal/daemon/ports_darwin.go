package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

func listeningPorts(ctx context.Context) ([]machines.Port, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Use the system binary and machine-readable fields. Never resolve
	// hostnames or service names.
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "+c", "0", "-iTCP", "-sTCP:LISTEN", "-Fpctn")
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		// lsof exits 1 when there are no matching sockets.
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(exit.Stderr) > 0 {
			return nil, err
		}
	}
	return parseListeners(data)
}

func parseListeners(data []byte) ([]machines.Port, error) {
	var ports []machines.Port
	var process, family string
	var pid int
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		if len(line) < 2 {
			continue
		}
		field := line[1:]
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(field)
			process, family = "", ""
		case 'c':
			process = field
		case 't':
			family = field
		case 'n':
			if strings.HasPrefix(field, "*:") {
				if family == "IPv6" {
					field = "[::]" + field[1:]
				} else {
					field = "0.0.0.0" + field[1:]
				}
			}
			addr, err := netip.ParseAddrPort(field)
			if err == nil {
				ports = append(ports, machines.Port{Number: addr.Port(), Address: addr.Addr(), Process: process, PID: pid})
			}
		}
	}
	return ports, scanner.Err()
}
