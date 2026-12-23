//go:build windows

package homeci

import (
	"os"
	"unsafe"
)

var (
	getConsoleMode = kernel32.NewProc("GetConsoleMode")
	setConsoleMode = kernel32.NewProc("SetConsoleMode")
)

func singleKeyMode(input *os.File) (func(), error) {
	var original uint32
	fd := input.Fd()
	if ok, _, err := getConsoleMode.Call(fd, uintptr(unsafe.Pointer(&original))); ok == 0 {
		return nil, err
	}
	const processedInput, lineInput, echoInput = 1, 2, 4
	mode := original &^ (processedInput | lineInput | echoInput)
	if ok, _, err := setConsoleMode.Call(fd, uintptr(mode)); ok == 0 {
		return nil, err
	}
	return func() { setConsoleMode.Call(fd, uintptr(original)) }, nil
}
