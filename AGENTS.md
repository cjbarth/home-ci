# AGENTS.md

For coding agents and people: how to set home-ci up for someone, and the
working agreements for changing it. [README.md](README.md) says what home-ci
does, [docs/hosts.md](docs/hosts.md), Limits, what it cannot do yet, and
[docs/releasing.md](docs/releasing.md) how a release is made and tested.

## Setting home-ci up for someone

[README.md](README.md), Get started, is the procedure. This is what an agent
needs on top of it.

**Check the host first.** If a check fails, stop and tell the person what to
change.

- Windows, in Terminal (Admin):
  - `(Get-CimInstance Win32_OperatingSystem).Caption` names Windows 11 Pro,
    Enterprise or Education.
  - `(Get-CimInstance Win32_ComputerSystem).HypervisorPresent` or
    `(Get-CimInstance Win32_Processor).VirtualizationFirmwareEnabled` is
    `True`. If neither is, virtualization is off in the firmware.
  - `Get-PSDrive C` shows the free space that README.md, What you need,
    asks for.
- Mac, as the person's own user, not root: `uname -m` is `arm64`,
  `sw_vers -productVersion` is 26 or later, `brew --version` works, and
  `df -h ~` shows the free space.

**Only the person can do these.** Tell them what to do at each one, and wait:

- select Create, and then install the App, in the browser (`create-app`);
- restart Windows when `install` turns on Hyper-V (it exits with 3010);
- over SSH, run `.\home-ci.exe install` once at the PC itself: winget does
  not work in an SSH session before its version 1.31;
- type their password when home-ci asks for `sudo` on the Mac;
- turn on virtualization in the firmware, and stop the host from sleeping.

**Long commands.**

- `create-app` serves a page on 127.0.0.1 for a browser on the same
  computer. It stores the App's key when GitHub sends the browser back,
  which can take the person minutes. Run it with no timeout, or in the
  background, and do not stop it before it prints `## Install it on`.
  Stopped earlier, it can leave an App on GitHub with no key stored: delete
  that App (GitHub, Settings, Developer settings, GitHub Apps) and run
  `create-app` again. After that, it waits up to 15 minutes for the
  installation; stopping it then loses nothing.
- Over SSH there is no browser on the host. Run `create-app` on the
  person's own computer. For each host, the person generates a key in the
  App's settings, and you move it to that host. Then run there the
  `configure-github` command that `create-app` prints (docs/hosts.md, Set up
  a host over SSH). Never copy a key from one host to another.
- `install` takes hours. Run it in the background, and follow `status` and
  `logs/provisioning.log` in the state folder. Stopping it is safe: the next
  run discards the unfinished image.

**Done** when the Next section of `status` says `Ready.`, and the workflow of
README.md, Get started, step 5, runs in the repository's Actions tab.

**Do not**, unless the person asks for it after reading docs/security.md:

- serve a public repository (`--public-repository`);
- turn off `lan_isolation`;
- run home-ci with `sudo` on the Mac;
- paste, commit or upload the App's private key, or copy it to another
  computer.

**When something fails**, read docs/troubleshooting.md. Run the command
again with `--debug` before the command, and read the logs in the state
folder: `C:\ProgramData\HomeCI\logs` or `~/.home-ci/logs`.

## Working agreements

### Checks

Run these before every commit, and say which ran:

```sh
gofmt -l .                  # prints nothing
go vet ./...
GOOS=windows go vet ./...
GOOS=darwin GOARCH=arm64 go vet ./...
go test ./...
```

Some tests need `bash` or `node`, and skip without them. The tests of the
Mac and of the host's tools run fake programs, so they run on Linux and the
Mac, not on Windows.


### Where code runs, and what it may use

- `cmd/home-ci` and `internal/homeci` are the program that runs on the
  hosts, one file for each system. Use Go's standard library only, and
  nothing newer than the Go version in `go.mod`. Code for one system goes
  in a file with a build constraint (`_windows.go`, `_darwin.go`), and the
  others still build: `create-app` also runs on Linux. Checks of the host
  and the installs of its tools are in `host.go`.
- `guest/` runs in the VMs while a base builds or a job starts. The program
  embeds these files, so a host needs nothing else. macOS has
  `/bin/bash` 3.2. Windows PowerShell 5.1 reads a `.ps1` file in the ANSI
  code page, so `.ps1` files are ASCII.
- `setup/` is a JavaScript action that runs on the runner's own Node.js. Use
  Node's built-in modules only, so it has no `node_modules` and no build.
- `examples/` are files that users copy. Keep them working: the tests parse
  the setup scripts.

### Rules

- Nothing names one user or one repository. Owners, labels and scripts
  come from the settings file.
- A job's log is input from the job. Check every record line strictly
  before a base build uses it (`internal/homeci/controller.go`).
- A pull request from a fork must never get a runner (docs/security.md).
- Docs use ASD-STE100 Simplified Technical English: short sentences, one
  instruction in each, active voice. They describe how things are now, not
  how they were. Release notes hold the history.
- The README is short: what home-ci is, what you need, and Get started.
  Reference goes in one page of `docs/` for each subject.
- Comments give reasons that the code cannot show, not what the code does.
- Keep a change to its subject. Change the docs in the same commit as the
  behavior that they describe.
