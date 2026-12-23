# home-ci

home-ci runs the GitHub Actions jobs of your repositories on your own
Windows PC or Mac. Each job runs in a new virtual machine (VM). home-ci
deletes the VM after the job, so each job starts clean.

| Host | Image | Label |
| --- | --- | --- |
| Windows PC | Ubuntu 22.04 x64 | `home-ci-ubuntu-x64` |
| Windows PC | Windows 11 x64 | `home-ci-windows-x64` |
| Mac | Ubuntu 22.04 ARM64 | `home-ci-ubuntu-arm64` |
| Mac | macOS with Xcode | `home-ci-macos-arm64` |
| Mac | Windows 11 ARM64 | `home-ci-windows-arm64` |

A job selects an image with its label:

```yaml
jobs:
  test:
    runs-on: home-ci-ubuntu-x64
    steps:
      - uses: actions/checkout@v4
      - run: make test
```

## What you need

- A host: a Windows 11 Pro, Enterprise or Education PC, or a Mac with
  Apple silicon and macOS 26 or later. You can use one of each.
  - On the PC, turn on virtualization in the firmware settings (Intel VT-x
    or AMD-V).
  - On the Mac, install [Homebrew](https://brew.sh).
- Free disk space: 30 GB for Ubuntu, 90 GB for Windows, 100 GB for macOS.
- A host that does not sleep. On the PC, type
  `powercfg /change standby-timeout-ac 0`. On the Mac, type
  `sudo pmset -c sleep 0`.
- A GitHub account.
- A Windows licence for each Windows image ([Hosts](docs/hosts.md)).

## Get started

Do these steps at the host. To use SSH, read
[Hosts](docs/hosts.md#set-up-a-host-over-ssh).

1. **Download home-ci.** Use a terminal, not a browser. macOS does not open
   a browser download of home-ci. There are two versions:
   - **Release:** the newest tested version.
   - **Edge:** the newest build of `main`, for tests.

   On the PC, right-click **Start** and select **Terminal (Admin)**. Then type
   one of these commands.

   Release:

   ```powershell
   curl.exe -fLo $HOME\home-ci.exe https://github.com/cjbarth/home-ci/releases/latest/download/home-ci-windows-amd64.exe
   ```

   Edge:

   ```powershell
   curl.exe -fLo $HOME\home-ci.exe https://github.com/cjbarth/home-ci/releases/download/edge/home-ci-windows-amd64.exe
   ```

   On the Mac, press Command-Space, type `Terminal` and press Return. Then
   type one of these commands.

   Release:

   ```sh
   curl -fLo ~/home-ci https://github.com/cjbarth/home-ci/releases/latest/download/home-ci-darwin-arm64 && chmod +x ~/home-ci
   ```

   Edge:

   ```sh
   curl -fLo ~/home-ci https://github.com/cjbarth/home-ci/releases/download/edge/home-ci-darwin-arm64 && chmod +x ~/home-ci
   ```

   home-ci is now in your home folder.

2. **Open the menu.** Type `~\home-ci.exe` on the PC or `~/home-ci` on the
   Mac. This works in all folders. On the PC, you can also double-click
   `home-ci.exe` in your home folder.
3. **Connect to GitHub.** Press **3** (Configuration), then **1** (GitHub
   connection). Answer the questions. Your browser opens GitHub. Select
   **Create GitHub App**. Then install the App on your repositories. On
   your second host, press **3**, then **1**, and answer `y`.
   home-ci tells you what to do. For more, read
   [GitHub App](docs/github-app.md).
4. **Build the images.** Press **1** (Manage images), then **1** (Build
   missing images). The first build takes hours. You can use the computer
   during the build.
   - The PC turns on Hyper-V and tells you to restart. Restart the PC, open
     the menu again and press **1**, then **1** again.
   - The Mac asks for your password two times.

   After the build, home-ci starts. It starts again each time that the
   computer starts.
5. **Use it.** Add this file to a repository as
   `.github/workflows/home-ci.yml`, and push it:

   ```yaml
   name: home-ci
   on: [push, workflow_dispatch]
   jobs:
     hello:
       runs-on: home-ci-ubuntu-x64
       steps:
         - uses: actions/checkout@v4
         - run: uname -a
   ```

   On a Mac, use the label `home-ci-ubuntu-arm64`. The job starts in less
   than one minute.

The menu shows the status of the host and the next step. Press a menu
number without Enter. Press **0** or **h** to go back, or **q** to quit.
Type text and press Enter when the prompt asks for a name, a path, or a
list of images.
Detailed status, storage requirements and logs are under **4** (Status
and logs). `--help` shows all the commands.

> **Warning:** Read [Security](docs/security.md) before you use home-ci for
> a public repository. Anyone can open a pull request.

## Read more

- [Hosts](docs/hosts.md): the PC, the Mac, SSH, settings, updates and
  removal.
- [GitHub App](docs/github-app.md): more hosts, other accounts and keys.
- [Images](docs/images.md): what an image contains, faster jobs with mise,
  and rebuilds.
- [iOS app deployment](docs/ios.md): install a successful iOS build on a paired device (experimental).
- [Security](docs/security.md)
- [Troubleshooting](docs/troubleshooting.md)
- [How it works](docs/how-it-works.md)
- [Releases](docs/releasing.md)
- [AGENTS.md](AGENTS.md): for a coding agent that sets up home-ci.
