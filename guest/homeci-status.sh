#!/bin/bash
# The installer and the runner use the same guest status messages.
# Tart exposes the macOS serial device as tty.virtio (or its callout device).
# On Linux the port is COM1 in Hyper-V and hvc0 in Tart.
status() {
  local line="HOMECI $*" port
  printf '%s\n' "$line"
  case "$(uname -s)" in
    Darwin)
      for port in /dev/cu.virtio* /dev/tty.virtio*; do
        if [ -c "$port" ] && [ -w "$port" ]; then
          (printf '%s\n' "$line" > "$port") 2>/dev/null || true
          break
        fi
      done
      ;;
    *)
      for port in /dev/ttyS0 /dev/hvc0; do
        if [ -w "$port" ]; then
          (printf '%s\n' "$line" > "$port") 2>/dev/null || true
        fi
      done
      ;;
  esac
}
