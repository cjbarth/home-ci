#!/bin/bash
# A setup script for an Ubuntu image (docs/hosts.md, Settings): Docker from
# Ubuntu's archive, which the job user can use without sudo. Its daemon is a
# service, which mise's [bootstrap.packages] does not set up.
set -euo pipefail
apt-get install -y --no-install-recommends docker.io
usermod -aG docker "$HOMECI_JOB_USER"
systemctl enable docker.service docker.socket
