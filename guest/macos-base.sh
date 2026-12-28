#!/bin/bash
# Prepares a macOS base image from Cirrus Labs' Xcode image: Xcode's first
# launch, the iOS, watchOS and tvOS platforms, mise, the tools and
# packages that jobs used since the last refresh (tools.txt), and the setup
# scripts of the host's settings (setup-*.sh).
# Each job's checkout decides its versions (README.md, Baked tools and
# packages), so nothing here reads the repository.
# The host runs it as root through tart exec; bake-tools.sh, tools.txt, the
# setup scripts and job-agent.sh are beside it.
# macOS runs /bin/bash 3.2, so this script uses nothing newer.
set -euo pipefail
src="$(cd "$(dirname "$0")" && pwd)"
. "$src/homeci-status.sh"
trap 'status base-failed "line $LINENO: $BASH_COMMAND"' ERR
[ "$(id -u)" = 0 ]
[ "$(uname -m)" = arm64 ]
# Cirrus Labs' images have one user, admin, with passwordless sudo.
user=admin
home=/Users/admin
as_user() { sudo -u "$user" -H env PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" "$@"; }

status base-step xcode
xcodebuild -license accept
xcodebuild -runFirstLaunch
as_user xcodebuild -version
# With three numbers, as mise-xcode names a release: 27.3 is 27.3.0.
xcode="$(as_user xcodebuild -version | awk 'NR == 1 { split($2, v, "."); printf "%d.%d.%d", v[1], v[2], v[3] }')"
status "base-step xcode: $xcode"
as_user xcrun --sdk macosx --show-sdk-version

status base-step platforms
# Xcode downloads each platform (its simulator runtime and support files) apart
# from itself, so a job for these platforms finds it, as on GitHub's hosted
# macOS runners. visionOS is left out: it is one of the largest, and few jobs
# need it (README.md, What a base contains).
status "base-step platforms: $(df -h / | awk 'NR == 2 { print $4 " free" }')"
for platform in iOS:iphoneos watchOS:watchos tvOS:appletvos; do
  name="${platform%%:*}"
  sdk="${platform#*:}"
  if ! as_user xcrun simctl list runtimes | grep -q "^$name "; then
    status "base-step platforms: downloading $name"
    as_user xcodebuild -downloadPlatform "$name"
  fi
  status "base-step platforms: $name SDK $(as_user xcrun --sdk "$sdk" --show-sdk-version)"
done

status base-step mise
as_user brew install mise
# mise's registry has no xcode, so a recorded one needs its plugin to bake.
as_user mise plugins install xcode https://github.com/qasim/mise-xcode ||
  status "base-step mise: the xcode plugin did not install"

status base-step tools
install -d -o "$user" -g staff /usr/local/share/mise
baked="$(as_user env HOMECI_XCODE="$xcode" bash "$src/bake-tools.sh" "$src/tools.txt")"
while read -r line; do status "base-step tools: $line"; done <<< "$baked"

status base-step setup
for script in "$src"/setup-*.sh; do
  [ -e "$script" ] || continue
  status "base-step setup: $(basename "$script")"
  HOMECI_JOB_USER="$user" bash "$script"
done

status base-step settings
# Indexing and update checks would compete with a job or change a clone.
mdutil -a -i off > /dev/null || true
softwareupdate --schedule off > /dev/null || true
pmset -a sleep 0 displaysleep 0 disksleep 0
# The host never logs in: a job VM reads its job from the job disc, and the
# base build uses the guest agent.
for service in com.openssh.sshd com.apple.screensharing; do
  launchctl disable "system/$service"
  launchctl bootout "system/$service" 2> /dev/null || true
done

status base-step agent
# The job agent copies this into the runner's .env, which sets each job's
# environment. Many tools, CocoaPods among them, need a UTF-8 locale.
mkdir -p /etc/homeci
printf '%s\n' "PATH=/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" \
  "LANG=en_US.UTF-8" "HOMECI_XCODE=$xcode" > /etc/homeci/runner.env
install -d -m 0755 /usr/local/libexec
install -m 0755 "$src/homeci-status.sh" /usr/local/libexec/homeci-status.sh
install -m 0755 "$src/job-agent.sh" /usr/local/libexec/homeci-job
cat > /Library/LaunchDaemons/org.homeci.job.plist <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>org.homeci.job</string>
  <key>ProgramArguments</key>
  <array><string>/bin/bash</string><string>/usr/local/libexec/homeci-job</string><string>--boot</string></array>
  <key>RunAtLoad</key><true/>
  <key>StandardOutPath</key><string>/var/log/homeci-job.log</string>
  <key>StandardErrorPath</key><string>/var/log/homeci-job.log</string>
</dict>
</plist>
EOF
chmod 0644 /Library/LaunchDaemons/org.homeci.job.plist
plutil -lint /Library/LaunchDaemons/org.homeci.job.plist

status base-step cleanup
rm -rf "$home/Library/Caches/"* /private/var/tmp/homeci 2> /dev/null || true

# The shutdown daemon must not inherit the guest agent stream.
status base-step shutdown
if ! /sbin/shutdown -h +1 < /dev/null > /var/log/homeci-shutdown.log 2>&1; then
  cat /var/log/homeci-shutdown.log
  status base-failed "could not schedule shutdown"
  exit 1
fi
status base-ready
