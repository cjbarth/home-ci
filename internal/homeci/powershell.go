package homeci

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const powershellPrelude = "$ErrorActionPreference = 'Stop'\n$ProgressPreference = 'SilentlyContinue'\n" +
	"[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)\n" +
	"$p = $env:HOMECI_PS_ARGS | ConvertFrom-Json\n"

// P are the parameters of a PowerShell script, which it reads as $p.
type P = map[string]any

// scriptFile writes a script, after the prelude, to a file named for its
// content in the scripts folder of the state root, and returns the file. The
// root is for SYSTEM and administrators only (secureRoot), and anyone there
// can read what home-ci runs. A file whose content differs is written again.
func scriptFile(script string) (string, error) {
	// The byte order mark makes Windows PowerShell read the file as UTF-8,
	// not in the ANSI code page.
	text := "\ufeff" + powershellPrelude + script
	sum := sha256.Sum256([]byte(text))
	dir := filepath.Join(stateRoot(), "scripts")
	path := filepath.Join(dir, "homeci-"+hex.EncodeToString(sum[:8])+".ps1")
	if data, err := os.ReadFile(path); err == nil && string(data) == text {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(dir, "homeci-*.tmp")
	if err != nil {
		return "", err
	}
	_, err = temp.WriteString(text)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		os.Remove(temp.Name())
		return "", err
	}
	return path, nil
}

// powershellCommand is Windows PowerShell running a script with params as $p.
func powershellCommand(ctx context.Context, script string, params P) (*exec.Cmd, error) {
	if params == nil {
		params = P{}
	}
	file, err := scriptFile(script)
	if err != nil {
		return nil, err
	}
	arguments, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	// Execution policies let local script files run with RemoteSigned.
	command := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy",
		"RemoteSigned", "-File", file)
	command.Env = append(os.Environ(), "HOMECI_PS_ARGS="+string(arguments))
	// After a stop, Wait gives a process that the script started, and that
	// holds its output, this long before it closes the pipes.
	command.WaitDelay = 5 * time.Second
	return command, nil
}

// powershellError is the error of a PowerShell process that failed.
func powershellError(err error, stdout, stderr []byte) error {
	details := strings.TrimSpace(string(stderr))
	if details == "" {
		details = strings.TrimSpace(string(stdout))
	}
	if len(details) > 3000 {
		details = details[len(details)-3000:]
	}
	if details == "" {
		details = "no error output"
	}
	code := -1
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	}
	return fmt.Errorf("PowerShell exit %d: %s", code, strings.ToValidUTF8(details, "\uFFFD"))
}

// powershell runs a Windows PowerShell script with params as $p, and decodes
// its JSON output into out, when out is not nil. Tests replace it.
var powershell = func(script string, timeout time.Duration, params P, out any) error {
	if timeout == 0 {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command, err := powershellCommand(ctx, script, params)
	if err != nil {
		return err
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("PowerShell did not finish within %s", timeout)
	}
	if err != nil {
		return powershellError(err, stdout.Bytes(), stderr.Bytes())
	}
	output := bytes.TrimSpace(stdout.Bytes())
	if out == nil || len(output) == 0 {
		return nil
	}
	return json.Unmarshal(output, out)
}

// powershellReports runs a Windows PowerShell script that writes a line of
// JSON now and then, and calls report with each line, until report returns
// false or an error, stop closes, or the script writes nothing for quiet. A
// script that ends before then is an error. It is one process where asking
// again would start a new one each time. Tests replace it.
var powershellReports = func(script string, params P, quiet time.Duration, stop <-chan struct{},
	report func(line []byte) (bool, error)) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command, err := powershellCommand(ctx, script, params)
	if err != nil {
		return err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		return err
	}
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- append([]byte(nil), scanner.Bytes()...)
		}
	}()
	// end stops the script. Wait closes the pipe, which ends the reads.
	end := func(result error) error {
		cancel()
		command.Wait()
		for range lines {
		}
		return result
	}
	timer := time.NewTimer(quiet)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				err := command.Wait()
				if err == nil {
					return fmt.Errorf("PowerShell ended before its last report: %s",
						strings.TrimSpace(stderr.String()))
				}
				return powershellError(err, nil, stderr.Bytes())
			}
			more, err := report(line)
			if err != nil || !more {
				return end(err)
			}
			timer.Reset(quiet)
		case <-stop:
			return end(nil)
		case <-timer.C:
			return end(fmt.Errorf("PowerShell reported nothing for %s", quiet))
		}
	}
}
