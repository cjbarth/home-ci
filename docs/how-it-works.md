# How it works

## A job

1. Each 30 seconds, the host asks GitHub for the queued jobs of each
   repository that it serves. It selects the oldest job with one of its
   labels. Labels in the `first` setting go first.
2. The host adds a one-job runner for that label to the job's repository.
   It makes a copy of the image: a differencing disk on Hyper-V, an APFS
   clone on the Mac.
3. The VM gets the runner registration and the address and SHA-256 of the
   current GitHub runner, on a read-only disc. The VM downloads the runner,
   checks it, and runs one job. The image holds no runner, because GitHub
   accepts only runners from the last 30 days.
4. The job installs what the image does not have.
5. The VM stops. The host deletes the VM and its disk. It records the tools
   and packages that the job used ([Images](images.md#baked-tools-and-packages)).

The job's time limit comes from GitHub. To change it, set `timeout-minutes`
in the workflow.

## Two hosts and one job

Two hosts that serve a label can each start a runner for one job. GitHub
gives the job to one runner. The other runner stops when no job of its label
waits in its repository. It stops after 15 minutes at most. After a
restart, the host finishes the clean-up that `active.json` records.

## Status lines

The VM sends `HOMECI` status lines to the host, through the serial port.
The Windows ARM64 VM on the Mac uses a 1 MiB status disk, because it has no
serial port that works. The host writes the lines to the VM's log. The job's
output stays on GitHub.

## Image builds

- home-ci builds an image from the scripts in [`guest/`](../guest). The
  program contains them, so a host needs no other files.
- Windows Setup starts from a copy of Microsoft's ISO. In the copy,
  Microsoft's `efisys_noprompt.bin` from the same ISO replaces the boot
  image, so Setup starts with no key press. home-ci deletes the copy after
  the build.
- home-ci publishes a new image only after its setup succeeds. Then it
  deletes the old image. `building.json` records a build, so home-ci can
  clean up a build that stopped.
- A build fails if, for one hour, the VM sends no new status and its disk
  grows by less than 32 MiB. Each image also has a time limit, from 2 hours
  for Ubuntu to 12 hours for Windows on the Mac.
- An automatic rebuild does not update the host's tools. `install` and
  `refresh` in a terminal update them.
