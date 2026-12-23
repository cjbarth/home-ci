# Releases

A release is a tag `vX.Y.Z` on a commit of `main`, and the GitHub release
of that tag, which holds the program for each system. Hosts move to a
release with `upgrade`, and workflows use the setup action of a release.

## Make a release

1. Run the checks of [AGENTS.md](../AGENTS.md), and test on the hosts
   (below).
2. Tag the commit of `main` and push the tag:

   ```sh
   git tag -a vX.Y.Z -m vX.Y.Z
   git push origin vX.Y.Z
   ```

3. The Build workflow ([`build.yml`](../.github/workflows/build.yml))
   runs the tests, builds the program for each system with the version
   `X.Y.Z` in it, and makes the GitHub release, with its files, their
   `SHA256SUMS`, and notes from the commits since the last release.

| File | System |
| --- | --- |
| `home-ci-windows-amd64.exe` | Windows PC |
| `home-ci-darwin-arm64` | Mac |
| `home-ci-linux-amd64`, `home-ci-linux-arm64` | Linux, for `create-app` |

The download links of README.md, Get started, point to the newest release:
a release is live once the workflow ends.

## Builds of main

Every push to `main` runs the same workflow, which builds the same files and
puts them in the `edge` prerelease, in place of the last build's. Its links
stay the same, for example
`https://github.com/cjbarth/home-ci/releases/download/edge/home-ci-windows-amd64.exe`.
`upgrade --to edge` moves a host to it. An edge build's version is
`edge-COMMIT`, with the full Git commit SHA. The edge release has this same
version as its title. A pull request runs only the tests.

Increase the version as [Semantic Versioning](https://semver.org) says. A
change that an older host or workflow cannot use, such as a new settings
format, a new record line or a new action input that is required, increases
the major version. Before 1.0.0, it increases the minor version.

## Test on the hosts

The unit tests cannot build an image or run a job, so test a release on a
Windows PC and a Mac, with a test repository that the App reaches:

1. On the PC, parse each PowerShell script. The command prints nothing when
   every script is correct:

   ```powershell
   foreach ($f in Get-ChildItem -Recurse -Filter *.ps1) { $t = $null; $e = $null; [void][System.Management.Automation.Language.Parser]::ParseFile($f.FullName, [ref]$t, [ref]$e); $e }
   ```

2. Build `ubuntu-x64` with the program to release (README.md, Build from
   source): run its `install`, or `refresh ubuntu-x64` when the host has
   the image.
3. Run [`examples/workflows/ci.yml`](../examples/workflows/ci.yml) in the
   test repository. The job runs on `home-ci-ubuntu-x64`, and `status` shows
   its tools and packages, to bake in at the next refresh.
4. Run `refresh ubuntu-x64`. The VM's log has a `baked` line for each tool
   and package, and the next job installs nothing.
5. Do steps 2 to 4 for `windows-x64`, then on the Mac for `ubuntu-arm64`,
   `macos-arm64` and `windows-arm64`, with a setup script on one image.
6. Open a pull request from a fork of a public test repository that the
   settings name. Its job gets no runner, and the controller log says why.

## Upgrade a host

In the host's home folder:

```sh
~/home-ci upgrade                   # Mac
~\home-ci.exe upgrade               # Windows PC, Terminal (Admin)
```

`upgrade` stays on the program's current channel (stable or edge).
`upgrade --check` shows the installed version and the selected release.
If both the program and the controller are up to date, nothing is installed.
Press **5** (Update home-ci) in the menu to update or switch channels.
`upgrade --to stable` moves to the newest stable release.
`upgrade --to edge` moves to the newest edge build.
`upgrade --to vX.Y.Z` moves to that stable release, also an older one.

`upgrade` downloads the release's program for the host's system, and checks
its SHA-256 against the release's `SHA256SUMS`. It replaces the program
that runs it, then runs the new one's `install`, naming the bases that the
host has. If those images are present, `install` updates only the controller.
It does not run Homebrew or rebuild the images. On Mac, authorize the
operation before home-ci waits for the current job. It copies the program
to the state folder and starts the controller again. If installation fails,
home-ci tries to start the controller. Run `start` if it cannot restart.

A release can change how a base is built. Check for updates shows this
as Configuration changed. The image uses the new recipe at its next
scheduled rebuild, or when you rebuild it manually.

## The setup action

A workflow names the release of the action that it uses:

```yaml
- uses: cjbarth/home-ci/setup@vX.Y.Z
```

The action and the hosts do not need the same release. The record lines that
the action prints change only with a major version.

## Base versions

Two bases name their operating system's version, so a release moves them:

- **Ubuntu:** `ubuntuRelease` in
  [`internal/homeci/seeds.go`](../internal/homeci/seeds.go) is the oldest
  LTS that still has standard support. When its support ends, move it to the
  next LTS (22.04 to 24.04 in April 2027), and update the table at the top
  of the README.
- **macOS:** `macosImage` in
  [`internal/homeci/tart.go`](../internal/homeci/tart.go) is Cirrus Labs'
  Xcode image for the newest macOS. When they publish images for the next
  macOS, move it to that image's name, and update the README.

Windows needs nothing: each build downloads Microsoft's current ISO.
