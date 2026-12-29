#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../dashboard"
test "$EUID" = 0
test -s dist/splitvpn-dashboard
cfg=/etc/splitvpn/wg-dashboard.env
test -s "$cfg"
dir=/opt/splitvpn-dashboard
env=/etc/splitvpn/monitor.env
units=/etc/systemd/system
backup=$(mktemp -d /var/backups/splitvpn-dashboard.XXXXXXXX)
echo "Backup $backup"
for f in "$dir"/{observe.sh,observe.nft.in,splitvpn-dashboard} "$cfg" "$env" "$units"/splitvpn-{dashboard,observe}.service; do
  if [[ -e "$f" ]]; then cp -a "$f" "$backup/"; fi
done
if [[ ! -e "$env" ]]; then
  [[ ${FI_PUBLIC:-} =~ ^[0-9.]*$ ]]
  install -m600 monitor.env.example "$env"
  sed -i "s/^FI_PUBLIC=.*/FI_PUBLIC=${FI_PUBLIC:-}/" "$env"
fi
mkdir -p "$dir" /var/lib/splitvpn-dashboard
install -m755 dist/splitvpn-dashboard "$dir/splitvpn-dashboard.new"
install -m755 observe.sh "$dir"
install -m644 observe.nft.in "$dir"
install -m644 splitvpn-{dashboard,observe}.service "$units"
systemctl daemon-reload
systemctl enable splitvpn-observe splitvpn-dashboard
systemctl restart splitvpn-observe
data=$(sed -n 's/^DATA_FILE=//p' "$cfg")
data=${data:-/var/lib/splitvpn-dashboard/samples.jsonl}
systemctl stop splitvpn-dashboard
trap 'if [[ -f "$backup/splitvpn-dashboard" ]]; then install -m755 "$backup/splitvpn-dashboard" "$dir/splitvpn-dashboard"; systemctl restart splitvpn-dashboard; fi' ERR
for f in "$data" "$data.sqlite" "$data.sqlite-wal"; do
  if [[ -f "$f" ]]; then cp -a "$f" "$backup/"; fi
done
mv "$dir/splitvpn-dashboard.new" "$dir/splitvpn-dashboard"
systemctl start splitvpn-dashboard
sleep 8
systemctl is-active --quiet splitvpn-dashboard
systemctl is-active --quiet splitvpn-observe
trap - ERR
echo "Monitoring active"
