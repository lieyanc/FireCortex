//go:build linux

package fs

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	// Linux ioctl numbers for fsxattr (from uapi/linux/fs.h).
	fsIOCFSGetXAttr = 0x801c581f
	fsIOCFSSetXAttr = 0x401c5820

	// FS_XFLAG_PROJINHERIT ensures subdirectories/files inherit the project ID.
	fsXFlagProjInherit = 0x00000200

	// Quota types and commands (from uapi/linux/quota.h and dqblk_xfs.h).
	prjQuota = 2

	qGetQuota  = 0x800007
	qSetQuota  = 0x800008
	qXGetQuota = ('X' << 8) + 3
	qXSetQLim  = ('X' << 8) + 4

	// XFS quota types (from uapi/linux/dqblk_xfs.h).
	xfsUserQuota  = 1 << 0
	xfsProjQuota  = 1 << 1
	xfsGroupQuota = 1 << 2

	// XFS quota field flags (from uapi/linux/dqblk_xfs.h).
	fsDQISofts = 1 << 0
	fsDQIHards = 1 << 1
	fsDQBSofts = 1 << 2
	fsDQBHards = 1 << 3

	// VFS quota valid flags (if_dqblk.dqb_valid).
	qifBLimits = 1 << 0
	qifILimits = 1 << 2

	xfsBlockBytes = 512
	vfsBlockBytes = 1024
)

type fsxattr struct {
	XFlags     uint32
	ExtSize    uint32
	NExtents   uint32
	ProjID     uint32
	CowExtSize uint32
	Pad        [8]byte
}

// fsDiskQuota mirrors Linux struct fs_disk_quota (uapi/linux/dqblk_xfs.h).
type fsDiskQuota struct {
	Version      int8
	Flags        int8
	FieldMask    uint16
	ID           uint32
	BlkHardLimit uint64
	BlkSoftLimit uint64
	InoHardLimit uint64
	InoSoftLimit uint64
	BCount       uint64
	ICount       uint64
	ITimer       int32
	BTimer       int32
	IWarns       uint16
	BWarns       uint16
	Padding2     int32
	RTBHardLimit uint64
	RTBSoftLimit uint64
	RTBCount     uint64
	RTBTimer     int32
	RTBWarns     uint16
	Padding3     int16
	Padding4     [8]byte
}

// ifDqblk mirrors Linux struct if_dqblk (uapi/linux/quota.h).
type ifDqblk struct {
	BHardLimit uint64
	BSoftLimit uint64
	CurSpace   uint64
	IHardLimit uint64
	ISoftLimit uint64
	CurInodes  uint64
	BTime      uint64
	ITime      uint64
	Valid      uint32
	Pad        uint32
}

// LinuxProjectQuotaBackend configures and queries Linux XFS / ext4 Project Quotas
// using pure Go syscalls (zero CGO).
type LinuxProjectQuotaBackend struct{}

// NewDefaultQuotaBackend returns the Linux XFS/ext4 Project Quota adapter.
func NewDefaultQuotaBackend() QuotaBackend {
	return &LinuxProjectQuotaBackend{}
}

func (b *LinuxProjectQuotaBackend) Name() string {
	return "linux-project-quota"
}

func qcmd(cmd, qtype uintptr) uintptr {
	return (cmd << 8) | (qtype & 0xff)
}

func isUnsupportedQuotaErrno(errno syscall.Errno) bool {
	switch errno {
	case syscall.ENOTTY, syscall.EOPNOTSUPP, syscall.ENOSYS,
		syscall.ESRCH, syscall.EPERM, syscall.EACCES, syscall.EINVAL, syscall.ENOENT:
		return true
	default:
		return false
	}
}

// EnsureUserQuota sets FS_XFLAG_PROJINHERIT + deterministic project ID on workspaceDir
// and configures hard byte and inode project quota limits via quotactl.
func (b *LinuxProjectQuotaBackend) EnsureUserQuota(userID, workspaceDir string, maxBytes, maxInodes int64) error {
	projID := ProjectIDForUser(userID)
	if err := setDirProjectID(workspaceDir, projID); err != nil {
		return err
	}

	dev, fsType, err := findMountDevice(workspaceDir)
	if err != nil {
		return ErrProjectQuotaUnsupported
	}
	if dev == "" || !strings.HasPrefix(dev, "/") {
		return ErrProjectQuotaUnsupported
	}

	switch fsType {
	case "xfs":
		return setXFSProjectQuota(dev, projID, maxBytes, maxInodes)
	case "ext4":
		return setVFSProjectQuota(dev, projID, maxBytes, maxInodes)
	default:
		// Try XFS first then VFS; return ErrProjectQuotaUnsupported if unsupported.
		if err := setXFSProjectQuota(dev, projID, maxBytes, maxInodes); err == nil {
			return nil
		}
		return setVFSProjectQuota(dev, projID, maxBytes, maxInodes)
	}
}

// GetUsage queries kernel-enforced XFS/ext4 project quota usage for userID.
func (b *LinuxProjectQuotaBackend) GetUsage(userID, workspaceDir string) (usedBytes, usedInodes int64, ok bool, err error) {
	dev, fsType, err := findMountDevice(workspaceDir)
	if err != nil || dev == "" || !strings.HasPrefix(dev, "/") {
		return 0, 0, false, ErrProjectQuotaUnsupported
	}
	projID := ProjectIDForUser(userID)
	switch fsType {
	case "xfs":
		ub, ui, qerr := getXFSProjectQuota(dev, projID)
		if qerr != nil {
			return 0, 0, false, qerr
		}
		return ub, ui, true, nil
	case "ext4":
		ub, ui, qerr := getVFSProjectQuota(dev, projID)
		if qerr != nil {
			return 0, 0, false, qerr
		}
		return ub, ui, true, nil
	default:
		return 0, 0, false, ErrProjectQuotaUnsupported
	}
}

func setDirProjectID(dir string, projID uint32) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()

	var attr fsxattr
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fsIOCFSGetXAttr, uintptr(unsafe.Pointer(&attr)))
	if errno != 0 {
		if isUnsupportedQuotaErrno(errno) {
			return ErrProjectQuotaUnsupported
		}
		return fmt.Errorf("FS_IOC_FSGETXATTR %q: %w", dir, errno)
	}

	if attr.ProjID == projID && (attr.XFlags&fsXFlagProjInherit) != 0 {
		return nil
	}

	attr.ProjID = projID
	attr.XFlags |= fsXFlagProjInherit
	_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fsIOCFSSetXAttr, uintptr(unsafe.Pointer(&attr)))
	if errno != 0 {
		if isUnsupportedQuotaErrno(errno) {
			return ErrProjectQuotaUnsupported
		}
		return fmt.Errorf("FS_IOC_FSSETXATTR %q: %w", dir, errno)
	}
	return nil
}

func setXFSProjectQuota(dev string, projID uint32, maxBytes, maxInodes int64) error {
	devPtr, err := syscall.BytePtrFromString(dev)
	if err != nil {
		return err
	}
	blocks := uint64((maxBytes + xfsBlockBytes - 1) / xfsBlockBytes)
	dq := fsDiskQuota{
		Version:      1,
		Flags:        xfsProjQuota,
		FieldMask:    fsDQBHards | fsDQBSofts | fsDQIHards | fsDQISofts,
		ID:           projID,
		BlkHardLimit: blocks,
		BlkSoftLimit: blocks,
		InoHardLimit: uint64(maxInodes),
		InoSoftLimit: uint64(maxInodes),
	}
	_, _, errno := syscall.Syscall6(
		syscall.SYS_QUOTACTL,
		qcmd(qXSetQLim, prjQuota),
		uintptr(unsafe.Pointer(devPtr)),
		uintptr(projID),
		uintptr(unsafe.Pointer(&dq)),
		0, 0,
	)
	if errno != 0 {
		if isUnsupportedQuotaErrno(errno) {
			return ErrProjectQuotaUnsupported
		}
		return fmt.Errorf("quotactl Q_XSETQLIM: %w", errno)
	}
	return nil
}

func getXFSProjectQuota(dev string, projID uint32) (int64, int64, error) {
	devPtr, err := syscall.BytePtrFromString(dev)
	if err != nil {
		return 0, 0, err
	}
	var dq fsDiskQuota
	_, _, errno := syscall.Syscall6(
		syscall.SYS_QUOTACTL,
		qcmd(qXGetQuota, prjQuota),
		uintptr(unsafe.Pointer(devPtr)),
		uintptr(projID),
		uintptr(unsafe.Pointer(&dq)),
		0, 0,
	)
	if errno != 0 {
		if isUnsupportedQuotaErrno(errno) {
			return 0, 0, ErrProjectQuotaUnsupported
		}
		return 0, 0, fmt.Errorf("quotactl Q_XGETQUOTA: %w", errno)
	}
	return int64(dq.BCount) * xfsBlockBytes, int64(dq.ICount), nil
}

func setVFSProjectQuota(dev string, projID uint32, maxBytes, maxInodes int64) error {
	devPtr, err := syscall.BytePtrFromString(dev)
	if err != nil {
		return err
	}
	blocks := uint64((maxBytes + vfsBlockBytes - 1) / vfsBlockBytes)
	dq := ifDqblk{
		BHardLimit: blocks,
		BSoftLimit: blocks,
		IHardLimit: uint64(maxInodes),
		ISoftLimit: uint64(maxInodes),
		Valid:      qifBLimits | qifILimits,
	}
	_, _, errno := syscall.Syscall6(
		syscall.SYS_QUOTACTL,
		qcmd(qSetQuota, prjQuota),
		uintptr(unsafe.Pointer(devPtr)),
		uintptr(projID),
		uintptr(unsafe.Pointer(&dq)),
		0, 0,
	)
	if errno != 0 {
		if isUnsupportedQuotaErrno(errno) {
			return ErrProjectQuotaUnsupported
		}
		return fmt.Errorf("quotactl Q_SETQUOTA: %w", errno)
	}
	return nil
}

func getVFSProjectQuota(dev string, projID uint32) (int64, int64, error) {
	devPtr, err := syscall.BytePtrFromString(dev)
	if err != nil {
		return 0, 0, err
	}
	var dq ifDqblk
	_, _, errno := syscall.Syscall6(
		syscall.SYS_QUOTACTL,
		qcmd(qGetQuota, prjQuota),
		uintptr(unsafe.Pointer(devPtr)),
		uintptr(projID),
		uintptr(unsafe.Pointer(&dq)),
		0, 0,
	)
	if errno != 0 {
		if isUnsupportedQuotaErrno(errno) {
			return 0, 0, ErrProjectQuotaUnsupported
		}
		return 0, 0, fmt.Errorf("quotactl Q_GETQUOTA: %w", errno)
	}
	return int64(dq.CurSpace), int64(dq.CurInodes), nil
}

func findMountDevice(targetPath string) (device, fsType string, err error) {
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		return "", "", err
	}
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	bestLen := -1
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		dev := fields[0]
		mountPoint := unescapeMountPath(fields[1])
		ft := fields[2]
		if mountPoint == "/" || absPath == mountPoint || strings.HasPrefix(absPath, mountPoint+"/") {
			if len(mountPoint) > bestLen {
				bestLen = len(mountPoint)
				device = dev
				fsType = ft
			}
		}
	}
	if bestLen < 0 {
		return "", "", errors.New("mount point not found")
	}
	return device, fsType, nil
}

func unescapeMountPath(p string) string {
	replacer := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return replacer.Replace(p)
}
