#!/bin/bash
# Installs the tools and system packages that jobs used since the last refresh
# (README.md, Baked tools and packages). The argument is a file with one entry
# on each line: a tool in mise's notation, or `package ` and a package of
# mise's [bootstrap.packages], with `=` and its pin if it has one.
# Tools go into mise's system directory, where the jobs of this base find
# them. mise has no android-ndk: the SDK manager installs that one into the
# Android SDK.
# HOMECI_XCODE is the version of a macOS image's one Xcode. A recorded xcode
# gets that version, because its platforms can come from jobs of an older image,
# and the download of another Xcode needs an Apple ID.
# It runs as the job user, which must own what it installs: rustup keeps
# toolchains for each user, Flutter writes into its own SDK, and Homebrew
# refuses root. The package managers that need root get it with sudo.
# The result goes to standard output, one line for each entry, and mise's own
# output to standard error. An entry that does not install fails nothing: the
# jobs install it.
# macOS runs /bin/bash 3.2, so this script uses nothing newer.
set -euo pipefail
tools=()
packages=()
ndks=""
while IFS= read -r entry; do
  case "$entry" in
    "package "*) packages+=("${entry#package }") ;;
    android-ndk@*) ndks="$ndks ${entry#*@}" ;;
    xcode@* | "xcode["*"]@"*) tools+=("${entry%@*}@${HOMECI_XCODE:-${entry##*@}}") ;;
    *) tools+=("$entry") ;;
  esac
done < "$1"
if [ "${#tools[@]}" = 0 ] && [ "${#packages[@]}" = 0 ]; then
  echo "no job has recorded a tool or package"
  exit 0
fi

# Packages first, because a tool can build against one. mise takes a pin only
# from a config file, and one package that does not install stops the others
# of an apt-get command, so each package gets its own file.
if [ "${#packages[@]}" -gt 0 ]; then
  work="$(mktemp -d)"
  folder="$work"
  if command -v cygpath > /dev/null; then folder="$(cygpath -w "$work")"; fi
  for package in "${packages[@]}"; do
    version=latest
    case "$package" in *=*) version="${package#*=}" ;; esac
    printf '[bootstrap.packages]\n"%s" = "%s"\n' "${package%%=*}" "$version" > "$work/mise.toml"
    # CI makes mise trust the file.
    if CI=true mise -C "$folder" bootstrap packages apply --yes >&2; then
      echo "baked package $package"
    else
      echo "not installed: package $package"
    fi
  done
  rm -rf "$work"
fi

if [ "${#tools[@]}" -gt 0 ]; then
  # One command for all of them, so that mise installs Ruby before a gem.
  mise install --system "${tools[@]}" >&2 || true
  for tool in "${tools[@]}"; do
    if mise where "$tool" > /dev/null 2>&1; then echo "baked $tool"; else echo "not installed: $tool"; fi
  done
  for ndk in $ndks; do
    for tool in "${tools[@]}"; do
      case "$tool" in android-sdk@*) ;; *) continue ;; esac
      sdk="$(mise where "$tool")" || continue
      mise exec "$tool" -- sdkmanager --sdk_root="$sdk" "ndk;$ndk" >&2 || true
      # The SDK manager exits with 0 for a package that it does not find.
      if [ -d "$sdk/ndk/$ndk" ]; then echo "baked android-ndk@$ndk"; else echo "not installed: android-ndk@$ndk"; fi
    done
  done
fi
# The downloads, which would double the space that the tools take.
mise cache clear >&2
