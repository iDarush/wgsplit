#!/usr/bin/env bash
set -euo pipefail

# shellcheck disable=SC1090
source "${SPLITVPN_ENV:-/etc/splitvpn/splitvpn.env}"
action="${1:-apply}"
case "$action" in
  apply|remove) ;;
  *) echo "Usage: cake.sh [apply|remove]" >&2; exit 2 ;;
esac

# Environments installed before CAKE support leave the interface untouched.
[[ -v CAKE_DOWN_MBIT ]] || exit 0
if [[ "$action" == apply && ! "$CAKE_DOWN_MBIT" =~ ^(0|[1-9][0-9]*)$ ]]; then
  echo "CAKE_DOWN_MBIT must be a non-negative integer." >&2
  exit 1
fi

if [[ "$action" == remove || "$CAKE_DOWN_MBIT" == 0 ]]; then
  ip link show dev "$WG_IN_IF" >/dev/null 2>&1 || exit 0
  action=remove
fi

# Reserve handle 45: for SplitVPN. Never replace an unrelated root queue.
queues="$(tc qdisc show dev "$WG_IN_IF")"
root="$(awk '$4 == "root" {print $2, $3}' <<<"$queues")"
if [[ "$action" == remove ]]; then
  if [[ "$root" == "cake 45:" ]]; then
    tc qdisc del dev "$WG_IN_IF" root handle 45: cake
  fi
  exit 0
fi

case "$root" in
  "noqueue 0:") op=add ;;
  "cake 45:") op=change ;;
  *) echo "Cannot enable CAKE on $WG_IN_IF: unexpected root queue '$root'." >&2; exit 1 ;;
esac

tc qdisc "$op" dev "$WG_IN_IF" root handle 45: cake \
  bandwidth "${CAKE_DOWN_MBIT}mbit" besteffort dual-dsthost
tc qdisc show dev "$WG_IN_IF"
