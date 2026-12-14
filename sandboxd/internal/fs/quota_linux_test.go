//go:build linux

package fs

import (
	"testing"
	"unsafe"
)

// Compile-time Linux kernel ABI struct size assertions verified during cross-compilation.
var (
	_ [28]byte  = [unsafe.Sizeof(fsxattr{})]byte{}
	_ [112]byte = [unsafe.Sizeof(fsDiskQuota{})]byte{}
	_ [72]byte  = [unsafe.Sizeof(ifDqblk{})]byte{}
)

func TestLinuxXFSAndVFSQuotaABIConstants(t *testing.T) {
	if xfsUserQuota != 1<<0 || xfsProjQuota != 1<<1 || xfsGroupQuota != 1<<2 {
		t.Fatalf("unexpected XFS quota type flags: user=%d proj=%d group=%d", xfsUserQuota, xfsProjQuota, xfsGroupQuota)
	}
	if fsDQISofts != 1<<0 || fsDQIHards != 1<<1 || fsDQBSofts != 1<<2 || fsDQBHards != 1<<3 {
		t.Fatalf("unexpected FS_DQ_* flags: isoft=%d ihard=%d bsoft=%d bhard=%d", fsDQISofts, fsDQIHards, fsDQBSofts, fsDQBHards)
	}
	if got := unsafe.Sizeof(fsxattr{}); got != 28 {
		t.Fatalf("expected sizeof(fsxattr)=28, got %d", got)
	}
	if got := unsafe.Sizeof(fsDiskQuota{}); got != 112 {
		t.Fatalf("expected sizeof(fs_disk_quota)=112, got %d", got)
	}
	if got := unsafe.Sizeof(ifDqblk{}); got != 72 {
		t.Fatalf("expected sizeof(if_dqblk)=72, got %d", got)
	}
}
