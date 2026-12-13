#!/bin/sh
# Install or update a system-wide service from a trusted source tree.
set -eu
umask 022
cd "$(dirname "$0")/.."
if [ "$(id -u)" != 0 ]; then echo "Run as root." >&2; exit 1; fi
if systemctl is-active --quiet minsh-server.service; then
  echo "Stop minsh-server.service before an update." >&2
  exit 1
fi
command -v uv >/dev/null || { echo "Install uv in the system PATH." >&2; exit 1; }
if ! id minsh >/dev/null 2>&1; then
  useradd --system --user-group --home-dir /var/lib/minsh --shell /usr/sbin/nologin minsh
fi
install -d -o root -g root -m 0755 /opt/minsh
install -d -o minsh -g minsh -m 0700 /var/lib/minsh
install -d -o root -g minsh -m 0750 /etc/minsh
if [ ! -e /etc/minsh/server.env ]; then
  install -m 0640 -o root -g minsh deploy/server.env.example /etc/minsh/server.env
fi
UV_PYTHON_INSTALL_DIR=/opt/minsh/python UV_PROJECT_ENVIRONMENT=/opt/minsh/.venv \
  uv sync --locked --managed-python --no-dev --no-editable --link-mode copy
install -o root -g root -m 0755 deploy/minsh-admin /usr/local/sbin/minsh-admin
install -o root -g root -m 0644 deploy/minsh-server.service /etc/systemd/system/minsh-server.service
systemctl daemon-reload
echo 'Set MINSH_PUBLIC_BASE_URL in /etc/minsh/server.env.'
echo 'On a new installation run minsh-admin init, then systemctl enable --now minsh-server.'
