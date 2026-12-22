//go:build !darwin && !linux

package homeci

import (
	"errors"
	"os"
)

// openPTY: only the Mac's Tart VMs use a terminal for their serial console.
func openPTY() (*os.File, *os.File, error) {
	return nil, nil, errors.New("no pseudo-terminal on this system")
}
