//go:build linux

package homeci

import (
	"bufio"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func terminalMode(t *testing.T, terminal *os.File) syscall.Termios {
	t.Helper()
	var mode syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, terminal.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&mode))); errno != 0 {
		t.Fatal(errno)
	}
	return mode
}

func TestTerminalChoiceReadsOneKeyAndRestoresMode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		key      byte
		want     string
		wantQuit bool
	}{
		{"number", '2', "2", false}, {"vim back", 'h', "h", false}, {"ctrl-c", 3, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary, terminal, err := openPTY()
			if err != nil {
				t.Skipf("pseudo terminal unavailable: %v", err)
			}
			defer primary.Close()
			defer terminal.Close()
			original := terminalMode(t, terminal)
			type result struct {
				answer string
				err    error
			}
			done := make(chan result, 1)
			go func() {
				answer, err := terminalChoice(terminal, bufio.NewReader(terminal))
				done <- result{answer, err}
			}()
			deadline := time.Now().Add(2 * time.Second)
			for terminalMode(t, terminal).Lflag&syscall.ICANON != 0 {
				if time.Now().After(deadline) {
					t.Fatal("terminal never entered single-key mode")
				}
				time.Sleep(time.Millisecond)
			}
			if _, err := primary.Write([]byte{tc.key}); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				if got.answer != tc.want || errors.Is(got.err, errEndOfInput) != tc.wantQuit || (!tc.wantQuit && got.err != nil) {
					t.Fatalf("result: %#v", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("key required Enter")
			}
			if got := terminalMode(t, terminal); got != original {
				t.Fatalf("console mode was not restored: %+v != %+v", got, original)
			}
		})
	}
}
