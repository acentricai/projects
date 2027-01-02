package connection

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/acentricai/projects/internal/link/computer"
	"golang.org/x/sys/unix"
)

func resources(ctx context.Context, v *computer.Info) error {
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return err
	}
	v.MemoryBytes = total
	// Darwin's loadavg has three uint32 averages and a native long scale.
	load, err := unix.SysctlRaw("vm.loadavg")
	if err != nil {
		return err
	}
	if len(load) < 24 || binary.NativeEndian.Uint64(load[16:]) == 0 {
		return fmt.Errorf("invalid load average")
	}
	v.Load1 = float64(binary.NativeEndian.Uint32(load)) / float64(binary.NativeEndian.Uint64(load[16:]))
	data, err := exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
	if err != nil {
		return err
	}
	// Count free and reclaimable pages, as with Linux's MemAvailable.
	for line := range strings.SplitSeq(string(data), "\n") {
		name, value, _ := strings.Cut(line, ":")
		if name == "Pages free" || name == "Pages inactive" || name == "Pages speculative" {
			var pages uint64
			if _, err := fmt.Sscan(value, &pages); err != nil {
				return err
			}
			v.FreeMemoryBytes += pages * uint64(os.Getpagesize())
		}
	}
	return nil
}
