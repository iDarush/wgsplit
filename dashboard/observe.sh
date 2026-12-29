#!/usr/bin/env bash
set -euo pipefail
if [[ "${1:-}" == stop ]]; then
  nft delete table ip splitvpn_observe
  exit
fi
for name in "$TUNNEL" "$WAN" "$CLIENT"; do
  [[ "$name" =~ ^[a-zA-Z0-9._-]+$ ]]
done
ip4() {
  ip -4 -o addr show dev "$1" scope global | awk 'NR==1 {sub(/\/.*/, "", $4); print $4}'
}
tun_ip=$(ip4 "$TUNNEL")
wan_ip=$(ip4 "$WAN")
[[ -n "$tun_ip" && -n "$wan_ip" ]]
{
  if nft list table ip splitvpn_observe >/dev/null 2>&1; then
    echo 'delete table ip splitvpn_observe'
  fi
  sed -e "s/@CLIENT@/$CLIENT/g" -e "s/@WAN@/$WAN/g" -e "s/@TUN@/$TUNNEL/g" \
      -e "s/@WAN_IP@/$wan_ip/g" -e "s/@TUN_IP@/$tun_ip/g" \
      /opt/splitvpn-dashboard/observe.nft.in
} | nft -f -
