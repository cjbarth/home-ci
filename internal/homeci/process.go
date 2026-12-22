package homeci

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// tool is the path of a tool that the host's setup installs.
func tool(name string) (string, error) {
	found, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s is missing; install and refresh install it with Homebrew", name)
	}
	return found, nil
}

// runTool runs a command to its end, within timeout, and returns its output;
// a failure carries the end of what it wrote to stderr.
func runTool(timeout time.Duration, env []string, stdin io.Reader, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Env = env
	command.Stdin = stdin
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := toolError(ctx, timeout, command.Run(), &stderr, name, args); err != nil {
		return "", err
	}
	return stdout.String(), nil
}

// runShown runs a long command whose own progress the person should see: what
// it writes goes to the terminal as it runs, and a failure carries the end of
// what it wrote to stderr.
func runShown(timeout time.Duration, env []string, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Env = env
	// A terminal goes to the command as it is, so that it can see a terminal
	// and redraw its progress in place; anything else is written under logMu.
	var terminal io.Writer = lockedLog{}
	if file, isFile := logOutput.(*os.File); isFile {
		terminal = file
	}
	var stderr bytes.Buffer
	command.Stdout, command.Stderr = terminal, io.MultiWriter(terminal, &stderr)
	return toolError(ctx, timeout, command.Run(), &stderr, name, args)
}

// lockedLog writes to logOutput under logMu.
type lockedLog struct{}

func (lockedLog) Write(p []byte) (int, error) {
	logMu.Lock()
	defer logMu.Unlock()
	return logOutput.Write(p)
}

func toolError(ctx context.Context, timeout time.Duration, err error, stderr *bytes.Buffer, name string, args []string) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s %s did not finish within %s", name, strings.Join(args, " "), timeout)
	}
	if err == nil {
		return nil
	}
	details := strings.TrimSpace(stderr.String())
	if len(details) > 2000 {
		details = details[len(details)-2000:]
	}
	if details != "" {
		details = ": " + details
	}
	return fmt.Errorf("%s %s: %v%s", name, strings.Join(args, " "), err, details)
}

// started is a process that home-ci started, and its end.
type started struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func startProcess(cmd *exec.Cmd) (*started, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &started{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *started) pid() int { return p.cmd.Process.Pid }

func (p *started) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// wait is true when the process ended within timeout.
func (p *started) wait(timeout time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// exitCode is the process's exit status: -1 while it runs or after a signal.
func (p *started) exitCode() int {
	if p.running() || p.cmd.ProcessState == nil {
		return -1
	}
	return p.cmd.ProcessState.ExitCode()
}

func (p *started) kill() {
	if p.running() {
		p.cmd.Process.Kill()
	}
}

func (p *started) terminate() {
	if p.running() && p.cmd.Process.Signal(syscall.SIGTERM) != nil {
		p.cmd.Process.Kill()
	}
}

func removeAll(path string) {
	if err := os.RemoveAll(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		logWarn("%s was not deleted: %v", path, err)
	}
}
