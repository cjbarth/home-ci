//go:build !windows

package homeci

import (
	"os"
	"syscall"
)

// datagramPair is a connected pair of Unix datagram sockets: one end for
// QEMU's network, one for Softnet's.
func datagramPair() (*os.File, *os.File, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, fd := range fds {
		// As Tart sets them: a frame burst must not overflow the pair.
		syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_SNDBUF, 1<<20)
		syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1<<20)
	}
	return os.NewFile(uintptr(fds[0]), "vm"), os.NewFile(uintptr(fds[1]), "softnet"), nil
}
