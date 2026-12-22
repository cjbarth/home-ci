package homeci

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	// The code logs as it works; a test that reads the log captures it.
	logOutput = io.Discard
	commandProgram = func() string { return "home-ci" }
	os.Exit(m.Run())
}

// fakeProgram writes a shell script named name into a folder at the front of
// PATH for the test.
func fakeProgram(t *testing.T, name, script string) string {
	folder := filepath.Join(t.TempDir(), "bin")
	must(t, os.MkdirAll(folder, 0o755))
	path := filepath.Join(folder, name)
	must(t, os.WriteFile(path, []byte("#!/bin/bash\n"+script), 0o755))
	t.Setenv("PATH", folder+string(os.PathListSeparator)+os.Getenv("PATH"))
	return path
}
