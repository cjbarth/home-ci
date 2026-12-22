//go:build windows

package homeci

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	procDiskFreeSpaceEx = kernel32.NewProc("GetDiskFreeSpaceExW")
	procLockFileEx      = kernel32.NewProc("LockFileEx")
	procIsUserAnAdmin   = syscall.NewLazyDLL("shell32.dll").NewProc("IsUserAnAdmin")
	procShellExecute    = syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW")
	procConsoleList     = kernel32.NewProc("GetConsoleProcessList")
)

// ownWindow reports whether Windows opened this console window for home-ci
// alone, as it does when File Explorer starts it. The window closes when
// home-ci ends.
func ownWindow() bool {
	ids := make([]uint32, 2)
	n, _, _ := procConsoleList.Call(uintptr(unsafe.Pointer(&ids[0])), uintptr(len(ids)))
	return n == 1
}

// elevate starts this program again, with args, as administrator: Windows
// asks the person first.
func elevate(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = syscall.EscapeArg(arg)
	}
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exe)
	parameters, _ := syscall.UTF16PtrFromString(strings.Join(quoted, " "))
	folder, _ := syscall.UTF16PtrFromString(directory)
	const showNormal = 1
	// ShellExecuteW returns a value above 32 when it starts the program.
	if r, _, _ := procShellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(parameters)), uintptr(unsafe.Pointer(folder)), showNormal); r <= 32 {
		return errors.New("Windows did not start home-ci as administrator")
	}
	return nil
}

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
