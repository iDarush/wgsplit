#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../dashboard"
test "$EUID" = 0
test -s dist/splitvpn-agent
backup=$(mktemp -d /var/backups/splitvpn-agent.XXXXXXXX)
echo "Backup $backup"
bin=/opt/splitvpn-agent/splitvpn-agent
unit=/etc/systemd/system/splitvpn-agent.service
env=/etc/splitvpn/agent.env
for f in "$bin" "$unit" "$env"; do
  if [[ -e "$f" ]]; then cp -a "$f" "$backup/"; fi
done
if [[ ! -e "$env" ]]; then install -Dm600 agent.env.example "$env"; fi
install -Dm755 dist/splitvpn-agent "$bin.new"
mv "$bin.new" "$bin"
install -m644 splitvpn-agent.service "$unit"
systemctl daemon-reload
systemctl enable splitvpn-agent
systemctl restart splitvpn-agent
sleep 3
systemctl is-active splitvpn-agent
ss -lntu | grep ':9827 '
