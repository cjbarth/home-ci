//go:build darwin

package homeci

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"
)

// The macOS terminal requests of <sys/ttycom.h>.
const (
	tiocptygrant = 0x20007454
	tiocptyunlk  = 0x20007452
	tiocptygname = 0x40807453
)

func ioctl(fd uintptr, request uintptr, arg uintptr) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, request, arg); errno != 0 {
		return errno
	}
	return nil
}

// openPTY opens a pseudo-terminal: its primary end, which reads what is
// written to the terminal, and the terminal.
func openPTY() (*os.File, *os.File, error) {
	primary, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var name [128]byte
	fd := primary.Fd()
	err = ioctl(fd, tiocptygrant, 0)
	if err == nil {
		err = ioctl(fd, tiocptyunlk, 0)
	}
	if err == nil {
		err = ioctl(fd, tiocptygname, uintptr(unsafe.Pointer(&name[0])))
	}
	if err != nil {
		primary.Close()
		return nil, nil, err
	}
	path := string(name[:bytes.IndexByte(name[:], 0)])
	secondary, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		primary.Close()
		return nil, nil, err
	}
	return primary, secondary, nil
}
