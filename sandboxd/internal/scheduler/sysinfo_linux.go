//go:build linux

package scheduler

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func readDiskUsage(dir string) (usedBytes, totalBytes int64) {
	if dir == "" {
		dir = "/"
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bfree * bsize
	if total >= free {
		return int64(total - free), int64(total)
	}
	return 0, int64(total)
}

func readMemoryUsage(sandboxMem int64) (usedBytes, totalBytes int64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return int64(ms.Sys) + sandboxMem, 0
	}
	defer f.Close()

	var memTotalKB, memAvailKB int64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			memTotalKB, _ = strconv.ParseInt(fields[1], 10, 64)
		case "MemAvailable:":
			memAvailKB, _ = strconv.ParseInt(fields[1], 10, 64)
		}
	}
	totalBytes = memTotalKB * 1024
	if memTotalKB >= memAvailKB {
		usedBytes = (memTotalKB - memAvailKB) * 1024
	}
	return usedBytes, totalBytes
}
