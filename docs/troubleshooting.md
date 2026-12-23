# Troubleshooting

The menu and `status` show the state of the host and the next step. To see
more about an error, put `--debug` before the command.

## Logs

The logs are in `C:\ProgramData\HomeCI\logs` or `~/.home-ci/logs`:

- `controller.log`: jobs and rebuilds.
- `provisioning.log`: image builds.
- One file for each VM, with the VM's output.

Press **4** (Status and logs), then **2** (View logs) to read them.
Press a number to select a log. Press **j**, **+** or **=** for the next page.
Press **k** or **-** for the previous page.
Press **0** or **h** to go back.

## A job stays queued

The job waits for a host that serves its label. Do these checks:

- **Label.** `runs-on` must be a label from the table in the README, or a
  label from the settings.
- **App.** The App must have access to the repository. On GitHub, open
  Settings, Applications, the App, Repository access.
- **Public repository.** home-ci serves it only if the settings name it
  ([Security](security.md)).
- **Host.** The host must have the image, and home-ci must run. A host that
  is off or asleep serves no job.
- **Rebuild.** Jobs wait while a due image rebuilds. If a rebuild fails,
  check the image status and logs. The controller retries after 6 hours.
  Other images can serve jobs between rebuild attempts.
- **Fork.** A pull request from a fork does not run. While it waits, no job
  of that label in that repository gets a runner. Cancel that run.

## Messages

**"The GitHub App ... is not installed on ACCOUNT".** Install the App from
the link in the message. If the App is private, only its owner can install
it. To make it public, open the App's settings, Advanced.

**"GitHub did not accept the App's key".** The key is for a different App,
or somebody deleted it. Generate a new key in the App's settings. Then
press **3** (Configuration), then **1** (GitHub connection), and answer `y`.

**"Run this in a terminal opened as administrator".** Right-click
**Start** and select **Terminal (Admin)**. Over SSH, use an administrator
account.

**"winget could not install ...".** In an SSH session, do the step one time
at the PC ([Hosts](hosts.md#set-up-a-host-over-ssh)).

**"home-ci.exe is not recognized" or "no such file".** Type the `~` too: `~\home-ci.exe` on the PC, `~/home-ci` on the Mac.

## Other problems

**An image build fails.** The old image continues to serve jobs.
`provisioning.log` shows the step that failed. Make sure that the disk has
sufficient free space. Then press **1** (Manage images), then **3** (Build or rebuild selected images) to try again.

**A job passes on GitHub but fails here.** The image has less software than
GitHub's images ([Images](images.md)). Install the missing software in the
job, or add it to the repository's mise config.

**Windows or macOS blocks home-ci.** A browser marks its downloads, and the
system then checks them. Download home-ci with `curl`, as in the README. Or
remove the mark: type `Unblock-File ~\home-ci.exe` on the PC, or
`xattr -d com.apple.quarantine ~/home-ci` on the Mac.
