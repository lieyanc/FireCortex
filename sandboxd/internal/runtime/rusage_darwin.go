//go:build darwin

package runtime

import (
	"os"
	"syscall"
)

func extractResourceUsage(ps *os.ProcessState) ResourceUsage {
	if ps == nil {
		return ResourceUsage{}
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return ResourceUsage{}
	}
	userMS := int64(ru.Utime.Sec)*1000 + int64(ru.Utime.Usec)/1000
	sysMS := int64(ru.Stime.Sec)*1000 + int64(ru.Stime.Usec)/1000
	// On macOS, ru_maxrss is reported in bytes.
	return ResourceUsage{
		CPUTimeMS:       userMS + sysMS,
		PeakMemoryBytes: ru.Maxrss,
	}
}
