//go:build darwin

package homeci

import (
	"os"
	"syscall"
	"unsafe"
)

func singleKeyMode(input *os.File) (func(), error) {
	var original syscall.Termios
	fd := input.Fd()
	if err := ioctl(fd, syscall.TIOCGETA, uintptr(unsafe.Pointer(&original))); err != nil {
		return nil, err
	}
	mode := original
	mode.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ISIG
	mode.Cc[syscall.VMIN], mode.Cc[syscall.VTIME] = 1, 0
	if err := ioctl(fd, syscall.TIOCSETA, uintptr(unsafe.Pointer(&mode))); err != nil {
		return nil, err
	}
	return func() { _ = ioctl(fd, syscall.TIOCSETA, uintptr(unsafe.Pointer(&original))) }, nil
}
