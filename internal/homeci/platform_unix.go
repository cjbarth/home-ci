//go:build !windows

package homeci

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

func diskFree(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// allocatedBytes is the host space a VM's disk file takes; -1 if it cannot
// be read.
func allocatedBytes(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Blocks) * 512
	}
	return info.Size()
}

func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func isAdmin() bool { return os.Geteuid() == 0 }

// ownWindow: a Mac's Terminal keeps its window open after home-ci ends.
func ownWindow() bool { return false }

func elevate([]string) error { return nil }

// openURL opens an address in the default browser.
func openURL(address string) {
	opener := exec.Command("xdg-open", address)
	if runtime.GOOS == "darwin" {
		opener = exec.Command("open", address)
	}
	if opener.Start() == nil {
		go opener.Wait()
	}
}

// detach starts a process in its own session, so it outlives a controller
// restart.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// fileOwner is the user ID that owns a file; -1 if it cannot be read.
func fileOwner(info os.FileInfo) int {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}
