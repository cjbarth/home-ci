//go:build linux

package homeci

import (
	"os"
	"syscall"
	"unsafe"
)

func singleKeyMode(input *os.File) (func(), error) {
	var original syscall.Termios
	fd := input.Fd()
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&original))); errno != 0 {
		return nil, errno
	}
	mode := original
	mode.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ISIG
	mode.Cc[syscall.VMIN], mode.Cc[syscall.VTIME] = 1, 0
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCSETS, uintptr(unsafe.Pointer(&mode))); errno != 0 {
		return nil, errno
	}
	return func() { syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCSETS, uintptr(unsafe.Pointer(&original))) }, nil
}
