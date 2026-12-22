//go:build windows

package homeci

import (
	"errors"
	"os"
)

// datagramPair: only the Mac's QEMU VMs use one.
func datagramPair() (*os.File, *os.File, error) {
	return nil, nil, errors.New("no datagram socket pair on Windows")
}
