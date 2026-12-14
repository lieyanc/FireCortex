//go:build darwin

package scheduler

import (
	"runtime"
	"syscall"
	"unsafe"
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
	totalBytes = darwinPhysicalMemory()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	usedBytes = int64(ms.Sys) + sandboxMem
	return usedBytes, totalBytes
}

func darwinPhysicalMemory() int64 {
	// CTL_HW = 6, HW_MEMSIZE = 24 on Darwin.
	mib := [2]int32{6, 24}
	var mem uint64
	n := uintptr(unsafe.Sizeof(mem))
	_, _, errno := syscall.Syscall6(
		syscall.SYS___SYSCTL,
		uintptr(unsafe.Pointer(&mib[0])),
		uintptr(len(mib)),
		uintptr(unsafe.Pointer(&mem)),
		uintptr(unsafe.Pointer(&n)),
		0,
		0,
	)
	if errno != 0 {
		return 0
	}
	return int64(mem)
}
