# Hosts

## Windows PC

- The PC must have Windows 11 Pro, Enterprise or Education. These editions
  have Hyper-V.
- The first build installs MSDL with winget. MSDL finds Microsoft's
  Windows ISO. Then home-ci turns on Hyper-V and tells you to restart.
- The Windows image does not activate. To activate it, set
  `hyperv.windows_product_key` in `config.json` before the build.
- home-ci runs as SYSTEM when the PC starts. Nobody must log in.
- The state folder is `C:\ProgramData\HomeCI`. It holds `config.json`, the
  App key and `logs`.

## Mac

- The Mac must have Apple silicon, macOS 26 or later, and
  [Homebrew](https://brew.sh).
- home-ci installs Tart, Softnet, QEMU and MSDL with Homebrew.
- home-ci asks for your password two times: for the VM network (Softnet)
  and for the boot service.
- home-ci runs as your user when the Mac starts. Nobody must log in.
- With FileVault on, a Mac that restarts stops at the login window. Use
  `sudo fdesetup authrestart` to restart one time without that stop.
- The Windows ARM64 image runs in QEMU. During its build, a VNC viewer at
  `127.0.0.1:5901` shows the VM.
- The state folder is `~/.home-ci`.
- To install apps from a successful iOS workflow on a paired device, select
  **3** (Configuration), then **2** (App deployments). See [iOS app deployment](ios.md).

## Set up a host over SSH

Turn on SSH at the host one time. Then do the steps of Get started in an SSH
session.

**PC.** In Terminal (Admin), type:

```powershell
Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0
Set-Service sshd -StartupType Automatic
Start-Service sshd
```

At the PC, also download home-ci and press **1** (Manage images), then
**1** (Build missing images) one time. winget does not work in an SSH
session before winget 1.31.

Connect with `ssh NAME@PC`. Use your account password, not your PIN. Type
`powershell` first. To restart, type `Restart-Computer`.

**Mac.** In System Settings, General, Sharing, turn on Remote Login.
Connect with `ssh NAME@MAC.local`. To restart, type `sudo shutdown -r now`.

**GitHub App.** A host in an SSH session has no browser. Make the App on
your own computer with `create-app`. On Linux, download
`home-ci-linux-amd64` or `home-ci-linux-arm64`. For each host:

1. Open <https://github.com/settings/apps> and select **Edit** next to your
   App. Select **Credentials**, then the **Key pairs** tab. Make a new key.
2. Move the key to the host: `scp FILE NAME@HOST:`.
3. Delete the key from your computer.
4. On the host, type the `configure-github` command that `create-app`
   showed, with `--private-key ~/FILE`.
5. Delete `~/FILE` on the host. home-ci keeps its own copy.

## Use the host as your own computer

- A job VM uses 4 CPU cores and 8 GB of memory. The settings `cpus` and
  `memory_gib` change this.
- To use the full computer, press **2** (Manage controller), then **1**,
  and confirm. The current job ends first. To start home-ci again, press
  **2**, then **1**, and confirm. GitHub cancels a job that waits for 24 hours.
- The screen can turn off. The computer must not sleep.
- A rebuild of an image uses the computer for hours. A due rebuild starts
  after the current job, even if the host is busy at night
  ([Images](images.md#rebuilds)).

## Settings

Each host reads `config.json` in its state folder. Only `github` is
necessary. home-ci writes it when you connect to GitHub.

```json
{
  "github": {"app_id": "123456", "key": "...", "owners": ["my-account", "my-org"],
             "public_repositories": ["my-account/my-site"]},
  "labels": {"ci": ["ubuntu-x64", "ubuntu-arm64"]},
  "first": ["ci"],
  "setup": {"ubuntu-x64": ["setup/docker.sh"], "windows-x64": ["setup/netfx3.ps1"]},
  "hyperv": {"cpus": 4, "memory_gib": 8, "lan_isolation": true},
  "refresh": {"week": 2, "night": 3}
}
```

- `public_repositories`: the public repositories that home-ci serves. Read
  [Security](security.md) first.
- `labels`: more labels, each with the images that can run its jobs. Here,
  a `runs-on: ci` job runs on one of the two Ubuntu images.
- `first`: labels whose jobs start before other jobs. For example, a check
  that a pull request must pass.
- `setup`: scripts that run at the end of an image build. A script on
  Ubuntu or macOS is a `.sh` file and runs as root. A script on Windows is a
  `.ps1` file and runs as SYSTEM. `HOMECI_JOB_USER` is the name of the job
  user. On Windows, exit code 3010 restarts Windows and runs the script
  again. [`examples/setup`](../examples/setup) has examples.
- `hyperv`, `tart`, `qemu`: the VM settings. They are `cpus`, `memory_gib`
  and, for Windows, `windows_product_key`. `hyperv` also has
  `lan_isolation`. Do not turn it off.
- `refresh`: when the host rebuilds its images. home-ci sets it at random.
  Change it from **1** (Manage images), **4** (Rebuild schedule).
  In the file, `week` is 0 to 4 and `night` is 0 (Monday) to 6 (Sunday).

## Update home-ci

Press **5** (Update home-ci) in the menu. Press **1** to update in the
current channel, or **2** to switch channels. The stable channel has tested
releases. The edge channel has the newest build of `main`, for tests.
The program's version identifies its channel. You can also use `upgrade`
to update in the current channel, `upgrade --to stable` or `upgrade --to edge`.
home-ci checks the download against `SHA256SUMS` before installation.
With the images in place, the update changes only the controller.
On Mac, enter your password when home-ci asks, before it stops the controller.
If the update fails and the controller stops, type `start` to start it again.

## Remove home-ci

Type `uninstall`. It stops home-ci after the current job. It deletes the
images, the VMs and the downloads. It keeps `config.json`, the App key and
the logs. Delete the state folder to remove them. Then delete the program.
If no host uses the GitHub App, uninstall it on GitHub.

## Build from source

Install [Go](https://go.dev) 1.24 or later. Then type:

```sh
git clone https://github.com/cjbarth/home-ci.git
cd home-ci
go build ./cmd/home-ci
```

For another system, set `GOOS` and `GOARCH`. For example,
`GOOS=windows GOARCH=amd64 go build ./cmd/home-ci` builds for a PC.

## Limits

- A Linux host is not supported.
- A host runs one job at a time.
- Each Windows VM needs a Windows licence.
- macOS VMs run only on Apple hardware, two at a time at most. Read the
  licences of Tart and of the Cirrus Labs images before you use them at
  scale.
- home-ci asks GitHub about each repository that it serves, each 30
  seconds. Many repositories make this slower. Give the App only the
  repositories that use home-ci.
