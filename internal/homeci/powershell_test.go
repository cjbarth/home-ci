//go:build !windows

package homeci

// Running PowerShell, with a fake powershell.exe, and reading the App's key.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePowerShellExe prints its parameters, its command line and whether its
// script file holds the script, as JSON, or fails as $FAIL says.
const fakePowerShellExe = `case "$FAIL" in
  silent) exit 1 ;;
  loud) echo "Remove-VM : no such VM" >&2; exit 3 ;;
esac
printf '{"args": %s, "command": "%s", "has_script": %s}' "$HOMECI_PS_ARGS" "$1 $2 $3 $4 $5" \
  "$(case "$(cat "$6")" in *'Get-VM -Name $p.name'*) echo true ;; *) echo false ;; esac)"
`

// psRoot makes a state root for the script files.
func psRoot(t *testing.T) string {
	root := t.TempDir()
	saved := stateRoot
	stateRoot = func() string { return root }
	t.Cleanup(func() { stateRoot = saved })
	return root
}

func TestPowerShellRunsAScriptFileWithItsParameters(t *testing.T) {
	psRoot(t)
	fakeProgram(t, "powershell.exe", fakePowerShellExe)
	var out struct {
		Args      P      `json:"args"`
		Command   string `json:"command"`
		HasScript bool   `json:"has_script"`
	}
	if err := powershell("Get-VM -Name $p.name", 0, P{"name": "hc-x"}, &out); err != nil ||
		out.Args["name"] != "hc-x" || !out.HasScript ||
		out.Command != "-NoProfile -NonInteractive -ExecutionPolicy RemoteSigned -File" {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestAScriptFileIsNamedForItsContentAndRestored(t *testing.T) {
	root := psRoot(t)
	path, err := scriptFile("Get-VM")
	must(t, err)
	if filepath.Dir(path) != filepath.Join(root, "scripts") || !strings.HasSuffix(path, ".ps1") {
		t.Fatalf("path %s", path)
	}
	data, err := os.ReadFile(path)
	must(t, err)
	if !strings.HasPrefix(string(data), "\ufeff"+powershellPrelude) || !strings.HasSuffix(string(data), "Get-VM") {
		t.Fatalf("content %q", data)
	}
	must(t, os.WriteFile(path, []byte("Remove-VM"), 0o644))
	again, err := scriptFile("Get-VM")
	must(t, err)
	restored, err := os.ReadFile(again)
	must(t, err)
	if again != path || string(restored) != string(data) {
		t.Fatalf("%s %q", again, restored)
	}
	if other, _ := scriptFile("Get-VHD"); other == path {
		t.Fatal("two scripts share a file")
	}
}

func TestPowerShellReportsUntilTheReaderStops(t *testing.T) {
	psRoot(t)
	fakeProgram(t, "powershell.exe", `for n in 1 2 3 4; do echo "{\"n\": $n}"; done; exec sleep 30`)
	var seen []string
	err := powershellReports("unused", nil, time.Minute, nil, func(line []byte) (bool, error) {
		seen = append(seen, string(line))
		return len(seen) < 3, nil
	})
	if err != nil || strings.Join(seen, ",") != `{"n": 1},{"n": 2},{"n": 3}` {
		t.Fatalf("%v %v", seen, err)
	}
}

func TestPowerShellReportsThatEndEarlyOrGoQuietAreErrors(t *testing.T) {
	psRoot(t)
	fakeProgram(t, "powershell.exe", `echo '{}'; echo "Get-VM : access denied" >&2; exit 5`)
	more := func([]byte) (bool, error) { return true, nil }
	if err := powershellReports("unused", nil, time.Minute, nil, more); err == nil ||
		err.Error() != "PowerShell exit 5: Get-VM : access denied" {
		t.Fatalf("%v", err)
	}
	fakeProgram(t, "powershell.exe", `echo '{}'; exec sleep 30`)
	if err := powershellReports("unused", nil, 200*time.Millisecond, nil, more); err == nil ||
		!strings.Contains(err.Error(), "reported nothing for 200ms") {
		t.Fatalf("%v", err)
	}
	stop := make(chan struct{})
	close(stop)
	if err := powershellReports("unused", nil, time.Minute, stop, more); err != nil {
		t.Fatalf("stopped: %v", err)
	}
}

func TestPowerShellReportsItsExitCodeAndError(t *testing.T) {
	psRoot(t)
	fakeProgram(t, "powershell.exe", fakePowerShellExe)
	for fail, want := range map[string]string{"silent": "PowerShell exit 1: no error output",
		"loud": "PowerShell exit 3: Remove-VM : no such VM"} {
		t.Setenv("FAIL", fail)
		if err := powershell(removeVM, 0, P{"name": "unused"}, nil); err == nil || err.Error() != want {
			t.Fatalf("%s: %v", fail, err)
		}
	}
}

func TestTheAppsKeyIsReadInEitherRSAForm(t *testing.T) {
	block, _ := pem.Decode(privateKeyPEM(t))
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	must(t, err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	for _, data := range [][]byte{privateKeyPEM(t), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})} {
		if parsed, err := parsePrivateKey(data); err != nil || !parsed.Equal(key) {
			t.Fatalf("%v", err)
		}
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecBytes, _ := x509.MarshalPKCS8PrivateKey(ec)
	for data, want := range map[string]string{"not a key": "not a PEM file",
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecBytes})): "no RSA private key"} {
		if _, err := parsePrivateKey([]byte(data)); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v", err)
		}
	}
}
