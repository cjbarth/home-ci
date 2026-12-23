//go:build !darwin && !linux && !windows

package homeci

import (
	"errors"
	"os"
)

func singleKeyMode(*os.File) (func(), error) { return nil, errors.New("single-key mode unavailable") }
