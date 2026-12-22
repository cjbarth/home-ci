#!/bin/bash
# Runs one GitHub Actions job in a disposable Linux or macOS VM, then the VM is
# discarded.
#   --boot   systemd or launchd starts it as root; the job is on a disc
#            labelled HOMECI, and the VM powers off at the end. No disc means
#            no job: it exits.
#   --stdin  the host passes the job on standard input and stops the VM itself.
# The job is key=value lines: name, jit, runner_url, runner_sha256.
# macOS runs /bin/bash 3.2, so this script uses nothing newer.
set -euo pipefail
mode="${1:-}"
system="$(uname -s)"
. "$(dirname "$0")/homeci-status.sh"

# Prints the job disc's mount point on macOS, mounting it if needed.
mac_disc() {
  local dev point
  for dev in $(diskutil list | awk '/^\/dev\/disk[0-9]+/ {print $1}'); do
    if diskutil info "$dev" 2> /dev/null | grep -Eq '^ *Volume Name: *HOMECI$'; then
      point="$(diskutil info "$dev" | sed -n 's/^ *Mount Point: *//p')"
      if [ -z "$point" ]; then
        diskutil mount readOnly "$dev" > /dev/null
        point="$(diskutil info "$dev" | sed -n 's/^ *Mount Point: *//p')"
      fi
      echo "$point"
      return 0
    fi
  done
  return 1
}

trap 'status job-failed "line $LINENO (exit $?)"' ERR
case "$mode" in
  --boot)
    status job-step waiting-for-job-disc
    if [ "$system" = Darwin ]; then
      point=""
      for _ in $(seq 60); do point="$(mac_disc)" && break; sleep 1; done
      if [ -z "$point" ]; then status job-no-disc; exit 0; fi
      trap 'status job-exit "$?"; shutdown -h now' EXIT
      # macOS can show the disc by its 8.3 name.
      status job-step read-job-disc
      job="$(cat "$point/job.txt" 2> /dev/null || cat "$point/JOB.TXT")"
      diskutil unmount force "$point" > /dev/null || true
      # launchd starts this before the network is up; systemd waits for it.
      status job-step waiting-for-network
      for _ in $(seq 60); do curl -fsS -o /dev/null --max-time 5 https://github.com && break; sleep 2; done
    else
      disc=/dev/disk/by-label/HOMECI
      for _ in $(seq 30); do [ -e "$disc" ] && break; sleep 1; done
      if [ ! -e "$disc" ]; then status job-no-disc; exit 0; fi
      trap 'status job-exit "$?"; systemctl poweroff' EXIT
      mkdir -p /run/homeci/disc
      mount -o ro "$disc" /run/homeci/disc
      status job-step read-job-disc
      job="$(cat /run/homeci/disc/job.txt)"
      umount /run/homeci/disc
    fi
    ;;
  --stdin)
    trap 'status job-exit "$?"' EXIT
    job="$(cat)"
    ;;
  *) echo "Usage: $0 --boot|--stdin" >&2; exit 2 ;;
esac

value() { printf '%s\n' "$job" | sed -n "s/^$1=//p" | head -n 1; }
name="$(value name)" jit="$(value jit)" url="$(value runner_url)" sha="$(value runner_sha256)"
[[ "$url" == https://github.com/actions/runner/releases/download/* ]]
[[ "$sha" =~ ^[0-9a-f]{64}$ ]]
[ -n "$jit" ]
status job-start "$name"

# The job runs as the base's build user: runner on the Ubuntu bases, and admin,
# the one user of Cirrus Labs' macOS images.
if [ "$(id -u)" = 0 ] && [ "$system" = Darwin ]; then
  run_as=(sudo -u admin -H --)
  home=/Users/admin
elif [ "$(id -u)" = 0 ]; then
  run_as=(runuser -u runner --)
  home=/home/runner
else
  run_as=(env)
  home="$HOME"
fi
env_file=/etc/homeci/runner.env
path="$(sed -n 's/^PATH=//p' "$env_file")"
run_as_user() {
  "${run_as[@]}" env -i HOME="$home" PATH="$path" LANG=C.UTF-8 "$@"
}
# Only report output from preparation commands on failure. The runner's
# registration and job output must not be copied into the host's status log.
run_step() {
  local step="$1" output code
  shift
  status job-step "$step"
  if output="$(run_as_user "$@" 2>&1)"; then
    return 0
  else
    code=$?
    while IFS= read -r line; do status job-detail "$line"; done <<< "$(printf '%s\n' "$output" | tail -n 20)"
    status job-failed "$step (exit $code)"
    return "$code"
  fi
}
dir="$home/actions-runner"
run_step prepare-runner bash -euc 'rm -rf "$1"; mkdir -p "$1"' _ "$dir"
run_step download-runner curl -fsSL --retry 3 "$url" -o "$dir/runner.tar.gz"
run_step verify-runner bash -euc '
  cd "$1"
  if command -v sha256sum >/dev/null; then check=(sha256sum -c -); else check=(shasum -a 256 -c -); fi
  printf "%s  runner.tar.gz\n" "$2" | "${check[@]}"' _ "$dir" "$sha"
run_step extract-runner bash -euc '
  cd "$1"
  tar -xzf runner.tar.gz
  rm runner.tar.gz
  cp "$2" .env' _ "$dir" "$env_file"
status job-step connect-runner
run_as_user bash -euc 'cd "$1"; exec ./run.sh --jitconfig "$2"' _ "$dir" "$jit"
