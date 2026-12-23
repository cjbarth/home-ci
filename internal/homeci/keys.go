package homeci

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// Only a choice uses single-key mode. Always restore the console before
// reading text, showing a child process, or handling a cancellation.
func terminalChoice(input *os.File, in *bufio.Reader) (string, error) {
	restore, err := singleKeyMode(input)
	if err != nil {
		// A console that cannot change modes can still use the menu.
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return "", errEndOfInput
		}
		return strings.TrimSpace(line), nil
	}
	defer restore()
	for {
		b, err := in.ReadByte()
		if err != nil || b == 3 || b == 4 {
			return "", errEndOfInput
		}
		if b == 27 {
			// A terminal sends arrow and function keys as escape sequences.
			// Ignore a sequence that arrived in the same read, rather than
			// interpreting (for example) Insert's digit as a menu choice.
			if in.Buffered() > 0 {
				next, _ := in.Peek(1)
				if next[0] == '[' || next[0] == 'O' {
					_, _ = in.ReadByte()
					for in.Buffered() > 0 {
						ch, _ := in.ReadByte()
						if ch >= 0x40 && ch <= 0x7e {
							break
						}
					}
				}
			}
			continue
		}
		if b == '\r' || b == '\n' {
			return "", nil
		}
		if b >= 32 && b <= 126 {
			return string(b), nil
		}
	}
}

func newMenu(ctl *Controller) *menu {
	in := bufio.NewReader(os.Stdin)
	return &menu{ctl: ctl, in: in, out: os.Stdout, key: func() (string, error) { return terminalChoice(os.Stdin, in) }}
}

func (m *menu) keyChoice(prompt string) (string, error) {
	if m.key == nil {
		return m.input(prompt)
	}
	fmt.Fprint(m.out, prompt)
	answer, err := m.key()
	fmt.Fprintln(m.out, answer)
	return answer, err
}

func (m *menu) selectKey() (string, error) {
	for {
		answer, err := m.keyChoice("Press a key: ")
		if err != nil {
			return "", err
		}
		switch strings.ToLower(answer) {
		case "q":
			return "", errEndOfInput
		case "h", "0":
			fmt.Fprintln(m.out)
			return strings.ToLower(answer), nil
		case "":
			continue
		default:
			fmt.Fprintln(m.out)
			return answer, nil
		}
	}
}

func (m *menu) pause() error {
	if m.key == nil {
		return nil
	}
	fmt.Fprintln(m.out)
	answer, err := m.keyChoice("Press any key to continue: ")
	if strings.EqualFold(answer, "q") {
		return errEndOfInput
	}
	return err
}
