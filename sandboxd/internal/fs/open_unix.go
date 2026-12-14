//go:build unix

package fs

import "syscall"

const openNonBlockFlag = syscall.O_NONBLOCK
