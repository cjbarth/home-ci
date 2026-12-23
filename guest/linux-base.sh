#!/bin/bash
# Prepares an Ubuntu base image: OS updates, a C and C++ compiler, mise, the
# tools and packages that jobs used since the last refresh (tools.txt), and
# the setup scripts of the host's settings (setup-*.sh). Each job's checkout
# decides its versions (README.md, Baked tools and packages), so nothing here
# reads the repository.
# Run as root from cloud-init; bake-tools.sh, tools.txt, the setup scripts,
# job-agent.sh and homeci-job.service are beside it.
set -euo pipefail
src="$(cd "$(dirname "$0")" && pwd)"
. "$src/homeci-status.sh"
trap 'status base-failed "line $LINENO: $BASH_COMMAND"' ERR
[ "$(id -u)" = 0 ]
export DEBIAN_FRONTEND=noninteractive
arch="$(dpkg --print-architecture)"
case "$arch" in
  amd64) runner_arch=x64 ;;
  arm64) runner_arch=arm64 ;;
  *) exit 1 ;;
esac

status base-step packages
apt-get update
apt-get -y -o Dpkg::Options::=--force-confold full-upgrade
# Jobs name what else they need in their mise config (README.md, What a base
# contains).
packages=(build-essential pkg-config curl ca-certificates git unzip xz-utils zip file python3)
apt-get install -y --no-install-recommends "${packages[@]}"

# Background updates and services would compete with a job or change a clone.
systemctl disable --now apt-daily.timer apt-daily-upgrade.timer || true
systemctl mask apt-daily.service apt-daily-upgrade.service unattended-upgrades.service || true
systemctl disable --now snapd.service snapd.socket snapd.seeded.service || true
# The host never logs in: a job VM reads its job from the job disc.
systemctl disable --now ssh.service ssh.socket || true

status base-step runner-user
id runner >/dev/null 2>&1 || useradd --create-home --shell /bin/bash runner
# The clone is the sandbox (README.md, Security), so jobs get sudo as on
# GitHub's hosted runners.
echo 'runner ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/runner
chmod 0440 /etc/sudoers.d/runner

status base-step mise
# Use the official standalone release, not its independently updated apt
# repository. Verify the executable against the release checksum.
releases=https://github.com/jdx/mise/releases
tmp="$(mktemp -d)"
curl -fsSL --retry 3 "$releases/latest/download/SHASUMS256.txt" -o "$tmp/sums"
read -r digest file < <(awk -v arch="$runner_arch" '$2 ~ ("^\\./mise-v[0-9][0-9.]*-linux-" arch "$") {print $1, $2; exit}' "$tmp/sums")
file="${file#./}"
tag="${file#mise-}"
tag="${tag%-linux-$runner_arch}"
curl -fsSL --retry 3 "$releases/download/$tag/$file" -o "$tmp/$file"
echo "$digest  $tmp/$file" | sha256sum -c -
install -m 0755 "$tmp/$file" /usr/local/bin/mise
rm -rf "$tmp"

status base-step tools
install -d -o runner -g runner /usr/local/share/mise
baked="$(runuser -u runner -- env HOME=/home/runner bash "$src/bake-tools.sh" "$src/tools.txt")"
while read -r line; do status "base-step tools: $line"; done <<< "$baked"

status base-step setup
for script in "$src"/setup-*.sh; do
  [ -e "$script" ] || continue
  status "base-step setup: $(basename "$script")"
  HOMECI_JOB_USER=runner bash "$script"
done

status base-step runner-dependencies
# The runner's own script installs the libraries its .NET runtime needs. Each
# job downloads the current runner; this copy is only for that script.
read -r runner_url runner_sha < <(curl -fsSL https://api.github.com/repos/actions/runner/releases/latest |
  RUNNER_ARCH="$runner_arch" python3 -c '
import json, os, sys
release = json.load(sys.stdin)
name = "actions-runner-linux-%s-%s.tar.gz" % (os.environ["RUNNER_ARCH"], release["tag_name"][1:])
asset = next(a for a in release["assets"] if a["name"] == name)
print(asset["browser_download_url"], asset["digest"].removeprefix("sha256:"))')
tmp="$(mktemp -d)"
curl -fsSL --retry 3 "$runner_url" -o "$tmp/runner.tar.gz"
echo "$runner_sha  $tmp/runner.tar.gz" | sha256sum -c -
tar -xzf "$tmp/runner.tar.gz" -C "$tmp"
"$tmp/bin/installdependencies.sh"
rm -rf "$tmp"

status base-step agent
# The job agent copies this into the runner's .env, which sets each job's
# environment.
mkdir -p /etc/homeci
printf '%s\n' "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" "LANG=C.UTF-8" \
  > /etc/homeci/runner.env
install -D -m 0755 "$src/homeci-status.sh" /usr/local/libexec/homeci-status.sh
install -D -m 0755 "$src/job-agent.sh" /usr/local/libexec/homeci-job
install -m 0644 "$src/homeci-job.service" /etc/systemd/system/homeci-job.service
systemctl enable homeci-job.service

status base-step cleanup
# Every clone gets a new MAC address, and cloud-init's network config matches
# the base VM's MAC, so clones would boot with no network.
rm -f /etc/netplan/*.yaml
cat > /etc/netplan/01-homeci.yaml <<'EOF'
network:
  version: 2
  ethernets:
    ethernet:
      match:
        name: "e*"
      dhcp4: true
EOF
chmod 0600 /etc/netplan/01-homeci.yaml
# cloud-init has done its one run; a clone must not repeat it.
touch /etc/cloud/cloud-init.disabled
apt-get -y autoremove --purge
apt-get clean
rm -rf /var/lib/apt/lists/* /tmp/* /var/tmp/*
# An empty machine-id makes each clone generate its own at boot.
truncate -s 0 /etc/machine-id
rm -f /var/lib/dbus/machine-id
status base-ready
