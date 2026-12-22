//go:build windows

package homeci

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	procDiskFreeSpaceEx = kernel32.NewProc("GetDiskFreeSpaceExW")
	procLockFileEx      = kernel32.NewProc("LockFileEx")
	procIsUserAnAdmin   = syscall.NewLazyDLL("shell32.dll").NewProc("IsUserAnAdmin")
)

func diskFree(path string) (uint64, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var free uint64
	if r, _, err := procDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&free)), 0, 0); r == 0 {
		return 0, err
	}
	return free, nil
}

// allocatedBytes is the size of a VM's disk file; -1 if it cannot be read.
func allocatedBytes(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return info.Size()
}

func lockFile(f *os.File) error {
	const exclusive, failImmediately = 0x2, 0x1
	var overlapped syscall.Overlapped
	if r, _, err := procLockFileEx.Call(f.Fd(), exclusive|failImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped))); r == 0 {
		return err
	}
	return nil
}

func isAdmin() bool {
	r, _, _ := procIsUserAnAdmin.Call()
	return r != 0
}

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// fileOwner: Windows files have no user ID.
func fileOwner(info os.FileInfo) int { return -1 }
