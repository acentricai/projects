package connection

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/acentricai/projects/internal/link/computer"
)

func resources(_ context.Context, v *computer.Info) error {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		var name string
		var kb uint64
		if _, err := fmt.Sscan(line, &name, &kb); err != nil {
			continue
		}
		switch name {
		case "MemTotal:":
			v.MemoryBytes = kb * 1024
		case "MemAvailable:":
			v.FreeMemoryBytes = kb * 1024
		}
	}
	load, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return err
	}
	_, err = fmt.Sscan(string(load), &v.Load1)
	return err
}
