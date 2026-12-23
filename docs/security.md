# Security

## The VM

- The VM is the sandbox. It has no host folder, no host password and no
  network share. Its only secret is the registration of its one-job runner.
- On the PC, rules on each VM's network adapter stop traffic to private and
  local addresses. DNS and DHCP to the Hyper-V gateway can pass. The host
  sets these rules, so a job cannot change them.
- On the Mac, each VM's network goes through Softnet. Softnet lets only
  internet traffic, and DHCP and DNS to the host, pass. It also stops a VM
  from using the addresses of another VM.

## The images

- home-ci checks each source image. Ubuntu's images must match Ubuntu's
  `SHA256SUMS`. Windows ISOs must match the SHA-256 on Microsoft's page.
  virtio-win must match a fixed SHA-256. The macOS image comes from Cirrus
  Labs, as Tart's users get it.
- Each repository that home-ci serves can add tools to the images
  ([Images](images.md#baked-tools-and-packages)). The jobs of all
  repositories then use these images. Serve only repositories whose jobs
  you trust.

## The host

- The App key stays on the host. Only SYSTEM and administrators can read
  `C:\ProgramData\HomeCI`. Only your user can read `~/.home-ci`.
- On the PC, home-ci controls Hyper-V with PowerShell script files in
  `C:\ProgramData\HomeCI\scripts`. You can read all that it runs.

## iOS deployments

- The host user must name a trusted repository, workflow, branch and paired
  device. Only a successful push or manual run on that branch can deploy.
- The artifact contains one IPA. The controller gives it to xtool, not to
  a shell. The workflow cannot select a host command or device.
- The standalone xtool CLI stores its Apple credentials on the Mac, not in
  the VM. Trust the code of the selected workflow and branch: its app will
  be installed on your device. Use a separate Apple account for development.

## Pull requests from forks

> **Warning:** A pull request from a fork must not run on your hosts.
> Anyone can open one, and its workflow can change `runs-on`.

- home-ci serves a public repository only when `public_repositories` in the
  settings names it.
- In a public repository, require approval for the workflows of all outside
  contributors: Settings, Actions, General.
- Send fork jobs to a GitHub runner. For example:
  `runs-on: ${{ github.event.pull_request.head.repo.fork && 'ubuntu-latest' || 'home-ci-ubuntu-x64' }}`.
- home-ci does not start a runner for a job of a fork. While such a job
  waits, home-ci starts no runner for that label in that repository. GitHub
  gives a runner to any job that it matches. Cancel the run to free the
  label.
- This is only a second protection. A fork job that comes while a VM starts
  can get its runner. Use the two steps above.
