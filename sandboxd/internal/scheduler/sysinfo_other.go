//go:build !linux && !darwin

package scheduler

import "runtime"

func readDiskUsage(_ string) (usedBytes, totalBytes int64) {
	return 0, 0
}

func readMemoryUsage(sandboxMem int64) (usedBytes, totalBytes int64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.Sys) + sandboxMem, 0
}
