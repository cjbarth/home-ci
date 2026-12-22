# home-ci

home-ci runs the GitHub Actions jobs of your repositories on your own
computers. Each job runs in a new virtual machine that is deleted after the
job, so every job starts clean, as on GitHub's hosted runners. One queue
serves every repository of the accounts and organizations that you name,
which GitHub's self-hosted runners cannot do for a personal account.

| Host | Image | Label |
| --- | --- | --- |
| Windows PC, Hyper-V | Ubuntu 22.04 x64 | `home-ci-ubuntu-x64` |
| Windows PC, Hyper-V | Windows 11 x64 | `home-ci-windows-x64` |
| Mac, Tart | Ubuntu 22.04 ARM64 | `home-ci-ubuntu-arm64` |
| Mac, Tart | macOS with Xcode and the iOS, watchOS and tvOS platforms | `home-ci-macos-arm64` |
| Mac, QEMU | Windows 11 ARM64 | `home-ci-windows-arm64` |

A job asks for an image by its label. It needs nothing else:

```yaml
jobs:
  test:
    runs-on: home-ci-ubuntu-x64
    steps:
      - uses: actions/checkout@v4
      - run: make test
```

## What you need

- **A host:** a Windows 11 Pro, Enterprise or Education PC (x64), or an
  Apple silicon Mac with macOS 26 or later. Use one, or one of each. Linux
  hosts are not supported yet (Limits).
  - The PC needs virtualization on in its firmware (Intel VT-x or AMD-V,
    also called SVM, in the UEFI or BIOS settings). home-ci turns on
    Hyper-V itself.
  - The Mac needs [Homebrew](https://brew.sh).
- **Disk space:** to build an image, 30 GB free for Ubuntu, 90 GB for
  Windows and 100 GB for macOS.
- **A host that stays awake.** A host that sleeps runs no job and stops a
  build. On the PC: `powercfg /change standby-timeout-ac 0`. On the Mac:
  `sudo pmset -c sleep 0`, or System Settings, Energy.
- **GitHub:** an account, and the repositories whose jobs to run, in it or
  in your organizations.
- **Windows licences** to activate the Windows guests (Windows PC).

Setting home-ci up with a coding agent? Point it at
[AGENTS.md](AGENTS.md): it says what the agent can do, and what you must do
yourself.

## Get started

Do this at each host, with its own keyboard and screen. To set up a host
from another computer instead, see Set up a host over SSH.

1. **Open a terminal on the host, and download home-ci.** Type these
   lines, and press Enter after each. Do not download home-ci with a
   browser: Windows and macOS then check it, and macOS refuses to open it
   (Troubleshooting).
   - On the PC: right-click the Start button, choose **Terminal (Admin)**,
     and select **Yes**. home-ci needs administrator rights to make VMs.

     ```powershell
     cd ~
     curl.exe -fLo home-ci.exe https://github.com/cjbarth/home-ci/releases/latest/download/home-ci-windows-amd64.exe
     ```

   - On the Mac: press Command-Space, type `Terminal`, and press Return.

     ```sh
     cd ~
     curl -fLo home-ci https://github.com/cjbarth/home-ci/releases/latest/download/home-ci-darwin-arm64
     chmod +x home-ci
     ```

   home-ci is this one program, in your home folder. In a new terminal
   later, `cd ~` goes back to it. On the PC, you can also double-click
   `home-ci.exe`: Windows asks to run it as administrator, and its menu
   opens.

2. **Connect to GitHub** (minutes, on the first computer only). Start
   home-ci with no command, `.\home-ci.exe` on the PC or `./home-ci` on the
   Mac, to open its menu, and choose **5. Connect to GitHub**. It asks two
   questions:
   - *Did you already make the App on another computer?* Answer `n` the
     first time. GitHub makes the App on the account that your browser is
     signed in to, and home-ci runs the jobs of that account's
     repositories.
   - *Will home-ci also run jobs for another account's or an
     organization's repositories?* Answer `n` if the repositories are all
     yours. Answer `y` to type the other names, for example your
     organization or a friend's account.

   Your browser opens GitHub's form with the permissions that home-ci
   needs: select Create GitHub App. GitHub then asks where to install it:
   choose your account and the repositories whose jobs to run. home-ci
   waits for the installation and lists the repositories that it reaches.
   If you named other accounts, it shows the link to send to their owners:
   each one installs the App on their repositories from that page. Each
   person who runs home-ci on their own computers makes their own App
   (GitHub App).

   Each other computer gets a key of its own: never copy a key between
   computers. On that computer, open the App's settings on GitHub (the first
   computer shows the link), and under Private keys, select Generate a
   private key. Then choose 5 in home-ci's menu there, answer `y`, and
   enter the App ID, the downloaded key file and the accounts that the first
   computer showed. home-ci keeps its own copy of the key, where only
   administrators can read it, and offers to delete the download. (The
   commands are `create-app` and `configure-github`; GitHub App explains
   them.)

3. **Build the images** (hours): `.\home-ci.exe install` on the PC,
   `./home-ci install` on the Mac.
   - On the PC, the first time, it installs MSDL with winget, turns on
     Hyper-V, and asks you to restart Windows. Restart, open Terminal
     (Admin) again, and type `cd ~` and `.\home-ci.exe install` again.
   - On the Mac, it installs Tart, QEMU and MSDL with Homebrew. It asks for
     your password twice: for the VMs' network, and for the boot service.

   Leave the terminal open until it ends. You can use the computer
   meanwhile. If the build stops, for example because the computer
   restarted, run `install` again: it builds the images that are missing.
   Name an image to build only that one, for example `install ubuntu-x64`.
   When the images are built, the controller starts. It starts again at
   every boot, before anyone logs in.

4. **Use it.** In a repository that the App reaches, add a workflow, for
   example `.github/workflows/home-ci.yml`:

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

   Use the label of an image that your host built: on a Mac,
   `home-ci-ubuntu-arm64` or `home-ci-macos-arm64`. Push it. Within a
   minute, the host starts a VM for the job: `status` shows it, and the
   repository's Actions tab shows the job running. If the
   repository is public, read Security first: anyone can open a pull
   request.

`status` shows what the host does and what to do next. With no command,
`.\home-ci.exe` and `./home-ci` open a menu that shows the same.
`--help` lists every command, and `COMMAND --help` its options. If something
goes wrong, see Troubleshooting.

## Set up a host over SSH

For a host with no screen, or in another room. Sit at the host once to
turn SSH on. After that, follow Get started in an SSH session from your own
computer, except for `create-app`, which needs a browser.

**On the PC**, in Terminal (Admin):

```powershell
Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0
Set-Service sshd -StartupType Automatic
Start-Service sshd
```

While you are at the PC, also do Get started step 1 and run
`.\home-ci.exe install` once. It installs MSDL with winget,
which does not work in an SSH session before its version 1.31, then turns
on Hyper-V and asks you to restart. (If Hyper-V was on already, it goes on
to build the images: let it run.)

Then connect with `ssh NAME@PC`. In the PC's terminal, `whoami` shows
`PC\NAME`. The password is your account's password, not its PIN. The
session starts in Command Prompt: type `powershell` first, and the commands
of Get started work as in Terminal (Admin). An administrator's SSH session
has administrator rights. When home-ci asks you to restart Windows, run
`Restart-Computer`, and connect again a few minutes later.

**On the Mac**, in System Settings, General, Sharing, turn on Remote Login.
Connect with `ssh NAME@MAC.local`: `whoami` in the Mac's Terminal shows
NAME, and Sharing shows the Mac's local hostname. Homebrew and `sudo` ask
for your password in the SSH session. To restart the Mac, run
`sudo shutdown -r now`.

**The GitHub App.** Run `create-app` on your own computer, which has a
browser. Download home-ci there as in step 1; on Linux, download
`home-ci-linux-amd64` or `home-ci-linux-arm64` as on the Mac. It
prints a `configure-github` command for the hosts. For each host, generate
a private key in the App's settings on GitHub, and move it to that host:
`scp FILE NAME@HOST:` puts it in your home folder there. Delete the
download. Then, on the host, run that command with `--private-key
~/FILE`; home-ci keeps its own copy, so delete `~/FILE` there too.

## Use the host as your own computer too

A host can be the computer that you work or play on. A job VM uses 4 CPU
cores and 8 GB of memory, and the rest stays yours; the settings `cpus` and
`memory_gib` change that (Windows PC, Mac). The controller runs whether or not anyone is logged in.

- To have the whole computer for a while, run `stop`: the controller
  finishes the current job and stops. `start` starts it again. Jobs wait in
  GitHub's queue meanwhile; GitHub fails a job that waits 24 hours.
- The computer must not sleep (What you need). Its screen can turn off.
- An image build holds the computer for hours. The controller starts the
  rebuilds that are due at night, between 01:00 and 06:00 (Automatic base
  maintenance).

## How a job runs

1. Each controller polls GitHub for the queued jobs of every repository that
   it serves and selects the oldest one with a label that it serves. Labels
   in the `first` setting go before the others. With no such job, it can
   rebuild a due base at night (Automatic base maintenance).
2. It registers a one-job (just-in-time) runner for that label in the job's
   repository, and makes a clone of the base: a differencing disk on
   Hyper-V, an APFS clone on the Mac.
3. The clone gets the runner registration, the URL of the current GitHub
   runner and its SHA-256 on a read-only job disc. The guest downloads that
   runner, checks the digest and runs one job. GitHub only sends jobs to
   runners within 30 days of the newest release, so no base holds a runner.
4. The job installs what it needs that the base does not hold. With mise, a
   pin change in a pull request takes effect in that pull request, with no
   base rebuild. GitHub controls the job's time limit; set
   `timeout-minutes` in the workflow if needed.
5. The guest powers off. The controller deletes the VM and its disk, and
   records the tools and packages that the job used (Baked tools and
   packages).

Two hosts that serve a label can each start a runner for one queued job.
GitHub assigns the job to one runner. The other retires when no job of its
label waits in its repository: the controller checks after two minutes,
then each minute. The controller deregisters an idle runner after at most 15 minutes and deletes
its VM. GitHub refuses to deregister a runner that has a job, so a job that
arrives at that moment keeps its VM. After a restart, the controller
finishes the clean-up that its journal (`active.json`) records.

## Faster jobs with mise (optional)

home-ci does not need [mise](https://mise.jdx.dev). A job installs what it
needs, as on any runner, and installs it again in every new VM. If a
repository pins its tools and system packages with mise, home-ci can do
better: the setup action installs them, and the next refresh of the image
bakes them in (Baked tools and packages), so later jobs start with them.

```yaml
jobs:
  build:
    runs-on: home-ci-ubuntu-x64
    steps:
      - uses: actions/checkout@v4
      - uses: cjbarth/home-ci/setup@main
      - run: cargo test
```

The repository's `mise.toml` names the tools in `[tools]` and the system
packages in `[bootstrap.packages]`, for example
[`examples/mise.toml`](examples/mise.toml). The action:

1. uses the image's mise. On a machine without mise, such as a GitHub-hosted
   runner, it downloads a mise release and checks it against the release's
   SHA-256 list;
2. installs the missing packages of `[bootstrap.packages]`, then the tools,
   with `--locked` when the folder has a `mise.lock`;
3. gives the later steps the tools and the variables of the config's `[env]`;
4. prints a `HOMECI` line for each package and tool, from which the next
   refresh bakes them in.

| Input | Default | Use |
| --- | --- | --- |
| `working-directory` | `.` | The folder of the mise config, in the workspace. |
| `packages` | `true` | `false` installs no packages. |
| `locked` | `auto` | `true` or `false` for mise's `--locked`; `auto` uses it when a `mise.lock` exists. |
| `mise-version` | `latest` | The mise release for a machine without mise. |

The action runs on the runner's own Node.js, so an image needs nothing for
it. A job that installs the Android NDK prints its own line (Baked tools and
packages). A private copy of home-ci shares its action only with the
repositories of the same account: in its settings, Actions, General, Access.

## What a base contains

A base holds what most builds need and little more, so that it suits any
repository:

- the operating system and its updates;
- Git and a C and C++ compiler: build-essential on Ubuntu, Xcode on macOS,
  the Visual Studio Build Tools with the C++ workload on Windows;
- the package manager: apt on Ubuntu, Homebrew on macOS, winget on Windows;
- the latest [mise](https://mise.jdx.dev);
- the tools and packages that its jobs used (Baked tools and packages);
- the setup scripts of the host's settings (Settings).

A job names everything else in its mise config: tools in `[tools]` and
system packages in `[bootstrap.packages]`. The first jobs install them, and
the next refresh bakes them. GitHub's hosted images hold much more, so a
workflow that comes from them can find a program or library missing. Add it
to the config:

```toml
[bootstrap.packages]
"apt:libgtk-3-dev" = "latest"
"brew:cmake" = { version = "latest", os = "macos" }
"winget:Kitware.CMake" = "latest"
```

mise skips an entry whose package manager the machine does not have, such
as apt on Windows. It can install Homebrew on Linux, though, so give a
Homebrew entry `os = "macos"`. [`examples/mise.toml`](examples/mise.toml) is
a complete config.

- Ubuntu also has pkg-config, curl, zip, unzip, xz, Python 3 and the
  libraries that the GitHub runner needs. Jobs run as `runner`, with `sudo`.
  It is the oldest Ubuntu LTS that still has standard support, so that
  programs built on it run on more Linux distributions: a program needs the
  C library (glibc) it was built against or a newer one. A home-ci release
  moves it to the next LTS when that support ends, for 22.04 in April 2027.
- Windows also has Developer Mode, so jobs can make symbolic links, and long
  paths. Jobs run as an administrator. Windows Update is off in clones.
- macOS: Cirrus Labs' image with the newest Xcode for macOS 27, with the
  iOS, watchOS and tvOS platforms and their simulators. Jobs run as
  `admin`, with `sudo`. Xcode downloads need an Apple ID, so the Mac does
  not install Xcode itself; macOS updates come with the newer image at a
  refresh. visionOS is one of the largest platforms and few jobs need it,
  so it is left out: for visionOS builds, add a setup script (Settings) that
  runs `sudo -u "$HOMECI_JOB_USER" -H xcodebuild -downloadPlatform visionOS`.

Windows Setup starts from a temporary copy of the verified Microsoft ISO, on
both hosts. In the copy, Microsoft's `efisys_noprompt.bin`, from the same ISO,
replaces the EFI boot image, so Setup starts without a key press. The VM boots
its system disk first, so the installer runs only until Setup has made that
disk bootable. The copy is deleted with the build.

The scripts in [`guest/`](guest) build the bases. The controller replaces
published bases on its maintenance rotation (next section). To rebuild a base manually,
run `refresh` or `refresh-due`.

### Baked tools and packages

A job prints a line in its log for each tool and each system package that it
uses. The setup action prints them (Faster jobs with mise):

- `HOMECI tool flutter@3.47.6`: a tool in mise's notation, with its install
  options if it has any, for example
  `HOMECI tool github:BurntSushi/ripgrep[bin_path="."]@14.1.1`. The options
  come from the mise config, or else from `mise.lock`, which also holds those
  of a version file such as the components and targets of
  `rust-toolchain.toml`.
- `HOMECI package apt:libgtk-3-dev`: a package of mise's
  `[bootstrap.packages]`, with `=` and its pin if it has one, for example
  `HOMECI package apt:curl=8.5.0-2ubuntu10`.
- `HOMECI tool android-ndk@<version>`: the Android NDK, which the Android SDK
  manager installs. A job that installs the NDK prints this line itself.

After the job, the controller reads the log from GitHub and records each
entry, with the time it was last seen, for the base that the job used. A
package has one entry, with the pin that the last job gave. `status` shows
the record, which is `tools.json` in the state folder. The jobs of all the
repositories that the hosts serve add to the same record.

A base build installs the record with [`bake-tools.sh`](guest/bake-tools.sh),
as the job user. First it installs each package with `mise bootstrap
packages apply`, because a tool can build against a package. Then it
installs the tools in mise's system folder, and the Android SDK manager
installs each NDK into the Android SDK there. A job finds them there and
installs only the others. The guest's log has a line for each entry:
`HOMECI base-step tools: baked <entry>`, or `HOMECI base-step tools: not
installed: <entry>`. An entry that does not install does not stop the build:
jobs install it.

When the new base is published, its record starts empty. A failed build keeps
the record for the next attempt. The first base of a host has no record, so
its jobs install their tools and packages until its next refresh.

A package from a source that the base does not have, such as a
`[bootstrap.apt.sources]` repository or a `[bootstrap.brew.taps]` tap, does
not install at the build: its jobs install it.

## VM logs

Provisioning and the one-job runner report progress with the same `HOMECI`
status format. The host saves the guest's status in `logs/<vm-name>.log`
and reports progress in its controller log. Hyper-V and Tart use the serial
port. QEMU on the Mac uses its existing 1 MiB status disk because its Windows
ARM64 guest has no compatible serial port. The status disk does not enable
a screen or share a host folder.

Runner status includes the disc, download, digest check, extraction,
runner connection and exit code. The host retains the logs after it deletes
the VM; the menu shows the same files for all bases and jobs. The runner's
job output stays on GitHub. The guest scripts take effect when the base is
rebuilt.

## Automatic base maintenance

The controller runs all the time and polls GitHub every 30 seconds, so it
needs no job to wake it. Each base has its own week in every five, which the
ISO week number (UTC) modulo five selects, and each host has a night of the
week. `install` picks the host's night, and a shift of all its bases' weeks,
at random. That way, hosts that serve the same base rebuild it at different
times: two such hosts pick the same week and night about one time in 35.
From the start of its night in its week (midnight, the host's time), the base
is due. The host rebuilds a due base when it has no queued job of its own and
its local time is between 01:00 and 06:00 (`MaintenanceHour` in
`internal/homeci/config.go`). A rebuild that starts at night can go past
06:00.

Each base's week before the host's shift:

| Slot | Base |
| --- | --- |
| 0 | `ubuntu-x64` |
| 1 | `windows-arm64` |
| 2 | `windows-x64` |
| 3 | `ubuntu-arm64` |
| 4 | `macos-arm64` |

`status` and `check-updates` show each base's next rebuild. If two hosts
that serve the same base show the same date, change `refresh` in one host's
settings (Settings).

The controller compares the base's publication date with the start of its
last assigned night. A rebuild that the host did not do in its week, for
example because it was off, stays due until the next night that it can. The
cycle is usually five weeks. The ISO week number resets
at the start of each ISO year, so the interval can be two to eight weeks
around that boundary. Missing, uninstalled bases do not build
automatically.

The updating host uses one VM at a time. It completes a rebuild before it
registers another runner. A job for a label that the other host also serves
can run there during this time. Other jobs for the updating host wait until
the rebuild ends.

The controller builds the replacement from its installed guest scripts.
It publishes the new base only after setup succeeds and then deletes the
old base. It removes obsolete downloaded Windows ISOs after it verifies
the current ISO. It records an in-progress base build in `building.json` so it can
discard an interrupted candidate or finish deleting the old base. If a
rebuild fails, the published base remains available and the next automatic
attempt waits at least six hours. The controller log records failures.
The automatic rebuild leaves the host's tools as they are: it runs no
winget, Homebrew or sudo. On the Mac, `install` and `refresh` run in a
terminal upgrade them.

A base build fails if it stalls: for an hour, the guest reports no new
setup status and its disk takes on less than 32 MiB of new data. Busy CPU
does not count as progress, because a guest stuck in a loop keeps its CPU
busy. The progress lines in the controller log show the disk's size and,
except for Tart VMs, the VM's share of the host's CPU, which tells a stuck
loop from an idle screen. Each base also has an overall time limit, from
2 hours for Ubuntu to 12 for Windows on the Mac.

## Management menu

On each host, run home-ci with no command in an interactive terminal:

- Windows, in Terminal (Admin): `.\home-ci.exe`
- Mac: `./home-ci`

The menu shows each image of the host, its age, the controller status, the
free disk space and the next step. It lets you build missing images, check
for updates, refresh selected images, set up the GitHub App, start or stop
the controller, read logs and upgrade home-ci. Commands with arguments do
not show the menu.

`check-updates` checks upstream metadata without a download of the image.
It compares the Ubuntu or Windows SHA-256, or the macOS OCI manifest digest,
with the source of the published base. Each new base also records a digest
of its guest files and provisioning code. Changes to these files mark the
base for refresh. Existing bases without this record report an unknown
recipe until their next refresh.

`refresh-due` manually refreshes installed bases with a new source, a changed
recipe or a scheduled rebuild due. A failed upstream check reports unknown;
it does not mark a base as current or as due unless the assigned week or
recipe requires a rebuild. Use `install` for missing bases. Automatic
maintenance follows only the assigned week, even when the source image
has not changed: system packages can have updates independently of the
source image.

## Security

- The VM is the sandbox. It has no host folder, no host credential and no
  network share. The only secret in it is the one-job runner registration.
- On Hyper-V, port rules on each VM's network adapter block outbound traffic
  to private, link-local and carrier-grade NAT addresses, except DNS and DHCP
  to the Hyper-V gateway. The host applies them, so a job cannot change them.
- On the Mac, every VM's network goes through Softnet, which passes only
  traffic to the internet, and DHCP and DNS to the host. It also stops a VM
  from using another VM's addresses.
- Every repository that the hosts serve adds to the record from which the
  bases are built (Baked tools and packages), and every job of every
  repository then runs on those bases. Serve only repositories whose jobs you
  trust.
- The GitHub App key stays on the host, in a folder that only SYSTEM and
  administrators can read (`C:\ProgramData\HomeCI`) or only the user can read
  (`~/.home-ci`).
- On the PC, home-ci drives Hyper-V through PowerShell script files in
  `C:\ProgramData\HomeCI\scripts`, so you can read everything it runs. While
  a base builds or a job runs, one PowerShell process reports the VM's state.
- A pull request from a fork must never run on these hosts, because anyone
  can open one and its workflow can change `runs-on`. The hosts serve a
  public repository only when the settings name it (Settings). In a public
  repository, require approval for the workflows of all external
  contributors (Settings, Actions, General), and give fork jobs a
  GitHub-hosted runner, for example `runs-on: ${{
  github.event.pull_request.head.repo.fork && 'ubuntu-latest' ||
  'home-ci-ubuntu-x64' }}`.
- The controller never starts a runner for the job of a pull request from a
  fork. While such a job waits, the controller starts no runner for that
  label in that repository, because GitHub gives a runner to any job that it
  matches. A runner of that label that waits for a job retires at its next
  check. Cancel the run to free the label. This is a second line of defence:
  a fork job that arrives while a VM starts can still get its runner.
- The bases start from images whose source is checked: Ubuntu's cloud images
  against Ubuntu's SHA256SUMS, Windows ISOs against the SHA-256 on
  Microsoft's download page, virtio-win against a pinned SHA-256. The macOS
  base trusts Cirrus Labs' published image, as Tart's own users do.

## Windows PC

Requirements: Windows 11 Pro, Enterprise or Education (for Hyper-V), and
licences for the Windows guests. The Windows base installs with Microsoft's
generic Windows 11 Pro key, which does not activate. To activate, set
`hyperv.windows_product_key` in `C:\ProgramData\HomeCI\config.json` before
you build the base.

In Terminal (Admin), in your home folder:

```powershell
.\home-ci.exe create-app
.\home-ci.exe install
.\home-ci.exe status
```

If another host has made the App already, run `configure-github` with its
ID and key in place of `create-app` (GitHub App).

`install`, `refresh`, `refresh-due` and `check-updates` first check the
PC: its edition, and virtualization in its
firmware. The first time, they install MSDL with winget, which finds the
link to Microsoft's Windows ISO, turn on Hyper-V, and ask you to restart
Windows. home-ci converts Ubuntu's cloud image to a Hyper-V disk itself. `install` builds
the bases that are missing; `refresh` rebuilds them. Use `refresh-due` to
apply the refresh policy. Name a base to build only that one, for example
`refresh windows-x64`. A refresh lets a running job finish first. It keeps the
old base until the new one works. If there is not sufficient free disk space,
the refresh fails and keeps the old base.

The Windows base takes hours: Windows Setup runs unattended from Microsoft's
current ISO, whose SHA-256 must match the one on Microsoft's download page,
and then Windows Update runs until nothing is left.

The controller runs at startup as SYSTEM, with nobody logged in.
`stop` lets the current job finish and then stops it; `start` starts it again.
Settings in `C:\ProgramData\HomeCI\config.json`, under `hyperv`: `cpus`
(default 4), `memory_gib` (8), `lan_isolation` (true) and
`windows_product_key`.

Logs are in `C:\ProgramData\HomeCI\logs`: `controller.log`, `provisioning.log`,
and one file for each VM with the guest's serial output. Provisioning reports
download progress and the latest guest setup status in the terminal.

## Mac

The Mac runs the same controller as a launchd daemon that starts at boot, as
the user who installed it, with nobody logged in. It runs one job at a time,
because a 16 GB Mac has room for one 8 GB VM.

| Base | VMs | First build |
| --- | --- | --- |
| `ubuntu-arm64` | Tart, from Ubuntu's cloud image | under an hour |
| `macos-arm64` | Tart, from Cirrus Labs' Xcode image (about 70 GB) | a few hours, mostly the download |
| `windows-arm64` | QEMU, from Microsoft's Windows 11 Arm64 ISO | several hours |

Homebrew must be installed, and Tart's Homebrew formula needs macOS 26 or
later. In Terminal, as your own user, in your home folder:

```sh
./home-ci create-app
./home-ci install ubuntu-arm64
./home-ci install
```

If another host has made the App already, run `configure-github` with its
ID and key in place of `create-app` (GitHub App).

`install`, `refresh`, `refresh-due` and `check-updates` install Tart, Softnet, QEMU and MSDL with Homebrew, and a
build upgrades them. home-ci asks for your password twice: to set Softnet's
setuid bit, which it needs to make the VM network, and to install the daemon
(`/Library/LaunchDaemons/org.homeci.controller.plist`).
`status`, `stop`, `start` and `refresh [bases]` work as on the PC. State and
logs are in `~/.home-ci`.

With FileVault on, a Mac that restarts waits at its login window, and runs
no job until someone logs in. `sudo fdesetup authrestart` restarts it once
without that wait, for example after an update.

`~/.home-ci/config.json` can set `"tart": {"cpus": 4, "memory_gib": 8}` and
`"qemu": {"cpus": 4, "memory_gib": 8, "windows_product_key": "..."}`.

Windows does not run on Virtualization.framework, so the Windows base runs
in QEMU. While it builds, a VNC viewer on the Mac at `127.0.0.1:5901` shows
the VM; job VMs have no screen. If MSDL does not list Microsoft's current
release yet, download the English Windows 11 Arm64 ISO from Microsoft's page
in a browser and put it in `~/.home-ci/iso` with a name that starts with
`windows-11-arm64-`; the controller uses it when its SHA-256 matches
Microsoft's.

## GitHub App

The hosts reach GitHub as a GitHub App, with these repository permissions:
Administration (write), Actions (read) and Metadata (read). GitHub has no
runners for a personal account, so each runner belongs to the repository of
its job, and a repository runner needs Administration (write). The App needs
no webhook, because the hosts poll.

`create-app` makes the App with GitHub's form, which fills in these
permissions, and stores its key on the host. It opens a page on this host in
a browser, which sends the form to GitHub. Then GitHub sends the browser back
to the host with a code that the host trades for the key. With
`--organization NAME`, the organization owns the App. Its name must be unique
on GitHub, so it is `home-ci-` and 6 random characters unless `--name` sets
it; the form can change it too, for example to a name that the owners of
other accounts recognize. To make the App
by hand, give it the permissions above and download a private key.

Install the App on each account and organization whose jobs the hosts run,
on all repositories or on the ones that you select. The hosts serve the
repositories that it reaches. Each poll asks GitHub about each of them,
eight at a time. An answer that did not change costs no rate limit, but it
takes time, so select only the repositories that use home-ci when you have
many. A private App installs only on the account
that owns it. To use one App for your personal account and your
organizations, make it public with `--public` ("Any account" can install
it). The hosts run only the jobs of the accounts that the settings name, so
an installation by another account gets no runner.

Register the App on every host. `create-app` registers it on its own host,
for the account that owns it and the accounts of its `--owner` options, and
prints the command for the other hosts. `configure-github` registers an App
that exists: `--app-id` and `--private-key` name it, and default to the App
of the host, and an `--owner` names each account and organization to serve.
Both list the repositories that the hosts serve, and the public ones that
they leave out. To serve one more account later, run `configure-github` with
an `--owner` for each account, the new one too. Changing GitHub settings
waits for the current job to finish, then restarts the controller if the host
has images. It does not rebuild the images. Each host has a key of its own,
which you generate in the App's settings: do not copy a key from one host to
another, commit it, or copy it into a guest. To shut out a host, delete its
key there.

### Several people

Each person who runs home-ci on their own computers makes their own App. Do
not send the App's key file to another person: with it, they get a token for
every account that the App is installed on, yours too.

To run the jobs of another person's repositories, name their account when
you make the App, and send them the App's install link. They install the App
on the repositories whose jobs your computers run. Before they install it,
they must know two things:

- The App gets Administration (write) on those repositories. With the key,
  you can change their settings and collaborators, and delete them.
- Their jobs, pull requests too, run on your computers, each in a fresh VM.
  Pull requests from forks never run there (Security).

Their computers can serve the same repositories with their own App. Then each
waiting job goes to the first runner that is ready, on either person's
computers. The other VM takes no job: home-ci stops it when no other job of
its label waits, or after 15 minutes.

## Settings

Each host reads `config.json` in its state folder (`C:\ProgramData\HomeCI`
or `~/.home-ci`). `configure-github` writes `github`, the only key that is
required:

```json
{
  "github": {"app_id": "123456", "key": "...", "owners": ["my-account", "my-org"],
             "public_repositories": ["my-account/my-site"]},
  "labels": {"ci": ["ubuntu-x64", "ubuntu-arm64"], "android": ["ubuntu-x64"]},
  "first": ["ci"],
  "setup": {"ubuntu-x64": ["setup/docker.sh"], "windows-x64": ["setup/netfx3.ps1"]},
  "hyperv": {"cpus": 4, "memory_gib": 8, "lan_isolation": true},
  "refresh": {"week": 2, "night": 3}
}
```

- `github`: `create-app` and `configure-github` write it.
  `public_repositories` names the public repositories whose jobs the hosts
  run (Security): `configure-github --public-repository OWNER/NAME`, once
  for each.
- `labels`: more labels, each with the images that can run its jobs,
  preferred first. Here a `runs-on: ci` job runs on either Ubuntu image.
- `first`: labels whose queued jobs go before the others, for example a
  required check that a pull request waits on.
- `setup`: for each image, scripts that end its build, in order, for what
  mise does not install: a service, a system setting, an optional feature.
  A relative path is relative to the state folder. On Ubuntu and macOS a
  script is a `.sh` file and runs as root; on Windows it is a `.ps1` file
  and runs as SYSTEM. `HOMECI_JOB_USER` names the job user. A script that
  fails stops the build. On Windows, exit code 3010 restarts Windows, and
  the script runs again after the restart. A change to a script makes its
  base due (Automatic base maintenance). [`examples/setup`](examples/setup)
  has examples.
- `hyperv`, `tart`, `qemu`: the VM settings of each host (Windows PC, Mac).
- `refresh`: when this host rebuilds its bases (Automatic base maintenance).
  `install` sets it at random. `week`, from 0 to 4, shifts every base's week;
  `night` is the weekday, from 0 (Monday) to 6 (Sunday).

A job for a host that is off stays queued until the host is back. A pull
request from a fork must not run on these hosts (Security).

## Troubleshooting

`status` shows the state of the host and its next step, and the menu shows
the same. The logs are in the state folder (VM logs). home-ci prints one
line for an error; add `--debug` before the command to see where it
happened.

**A job stays queued.** It waits for a host that serves its label:

- **The label.** `runs-on` must be the label of an image in the table at the
  top, or a label of the settings, spelled the same. `status` lists the
  labels of the settings.
- **The App.** Its installation must include the repository: in GitHub, the
  account's settings, Applications, the App, Repository access.
  `configure-github` lists the repositories that it reaches.
- **A public repository** runs only when the settings name it (Security).
  `configure-github` lists the public ones that it leaves out.
- **The host.** It must have built the image of that label, and its
  controller must run (`status`). A host that is off or asleep serves
  nothing, and the job waits until it is back: turn off sleep on the hosts.
- **A pull request from a fork** never runs on the hosts. While one waits,
  no job of that label in that repository gets a runner: cancel that run,
  or send fork jobs to a GitHub-hosted runner (Security).

**"The GitHub App ... is not installed on ACCOUNT".** Install it there from
the link in the message. A private App installs only on the account that
owns it: to serve another one, make the App public in its settings
(Advanced).

**"GitHub did not accept the App's key".** The App ID and the key file are
of different Apps, or the key was deleted in the App's settings. Generate a
new private key there and run `configure-github --private-key FILE` with an
`--owner` for each account.

**An image build fails.** The old image, if there is one, keeps serving
jobs. `provisioning.log` names the step that failed, and the VM's log holds
the guest's output (VM logs). `status` shows the free space, which a build
needs (What you need). `refresh IMAGE` tries again.

**A job passes on GitHub's runners but fails here.** The images hold less
than GitHub's: the operating system, Git, a compiler and the package
manager (What a base contains). Install the rest in the job, for example
with `sudo apt-get install -y`, or name it in the repository's mise config
(Faster jobs with mise).

**"home-ci.exe is not recognized" or "no such file".** The terminal is not
in the folder that has home-ci: `cd ~`.

**Windows blocks home-ci, or macOS cannot check it.** A browser marks the
files that it downloads, and Windows and macOS then check them; the `curl`
commands of Get started do not mark home-ci. Download it with them, or
remove the mark: `Unblock-File .\home-ci.exe` on the PC,
`xattr -d com.apple.quarantine home-ci` on the Mac.

**"Run this in a terminal opened as administrator".** Right-click the Start
button and choose Terminal (Admin). Over SSH, the account must be an
administrator of the PC.

**"winget could not install ...".** In an SSH session, run that command once
at the PC itself (Set up a host over SSH). At the PC, see winget's output
above the message.

## Limits

- Hosts are Windows PCs with Hyper-V and Apple silicon Macs. A Linux host is
  not supported yet.
- A host runs one job at a time. Two hosts can serve the same image: each
  starts a runner for a queued job, and the runner that gets no job retires.
- One GitHub App serves your personal account and your organizations only
  if it is public ("Any account" can install it). The hosts run only the
  jobs of the accounts that the settings name.
- Each Windows VM needs a Windows licence. The generic key installs Windows
  but does not activate it.
- macOS VMs run only on Apple hardware, two at a time at most. Check the
  licences of Tart and of the Cirrus Labs images before you use them at
  scale.
- Each host asks GitHub about every repository that it serves at each poll,
  eight at a time. An answer that did not change costs no rate limit, but
  many repositories make a poll slower: select only the repositories that
  use home-ci.
- mise's `[bootstrap.packages]` is new. Homebrew packages cannot be pinned,
  and Ubuntu removes old package versions, so packages are mostly
  `"latest"`.

## Remove home-ci

Run `uninstall`. It waits for the current job, removes the controller's
boot service, and deletes the host's bases, their VMs and the downloads. It
keeps the state folder's settings (`config.json`), the App key and the logs;
delete the folder to remove them. Then delete the program from your home
folder. If no host uses the GitHub
App any more, uninstall it in GitHub's settings. Runners need no clean-up:
each one is for one job only.

## Update the controller

Run `upgrade`. It downloads the newest release, checks it against the
release's `SHA256SUMS`, replaces the program, and installs it
([docs/releasing.md](docs/releasing.md)). `upgrade --check` shows the
installed version and the newest release, and `status` shows the installed
version.

To run a program that is not a release, build it (Build from source) and
run its `install`. It copies itself to the host's state folder and restarts
the controller after its current job. Name an installed base to update the
controller without building missing bases. A change in `guest/` takes
effect at the next rebuild of its bases.

## Build from source

With [Go](https://go.dev) 1.24 or later, on any computer:

```sh
git clone https://github.com/cjbarth/home-ci.git
cd home-ci
go build ./cmd/home-ci
```

That builds home-ci for the computer that runs it. Go builds it for another
host too: in a Mac or Linux shell,
`GOOS=windows GOARCH=amd64 go build ./cmd/home-ci` for a PC, and
`GOOS=darwin GOARCH=arm64 go build ./cmd/home-ci` for a Mac. Copy the
program to the host's home folder.
