#!/usr/bin/env bash
set -euo pipefail

BASE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export SPLITVPN_ENV="$tmp/env"
export log="$tmp/log"
export queue="noqueue 0:"
unset CAKE_DOWN_MBIT

# Simulate iproute2 without touching the host network.
ip() { [[ "$*" == "link show dev wg-test" ]]; }
tc() {
  if [[ "$*" == "qdisc show dev wg-test" ]]; then
    echo "qdisc $queue root refcnt 2"
  else
    echo "$*" >>"$log"
  fi
}
export -f ip tc
run() { bash "$BASE_DIR/scripts/cake.sh" "$@"; }

echo 'WG_IN_IF=wg-test' >"$SPLITVPN_ENV"
run apply
[[ ! -e "$log" ]]
echo 'CAKE_DOWN_MBIT=45' >>"$SPLITVPN_ENV"
run apply
queue="cake 45:"
run apply
echo 'CAKE_DOWN_MBIT=30' >>"$SPLITVPN_ENV"
run apply
run remove
echo 'CAKE_DOWN_MBIT=0' >>"$SPLITVPN_ENV"
run apply
queue="cake 8001:"
run remove
echo 'CAKE_DOWN_MBIT=45' >>"$SPLITVPN_ENV"
if run apply 2>/dev/null; then exit 1; fi
queue="noqueue 0:"
echo 'CAKE_DOWN_MBIT=-5' >>"$SPLITVPN_ENV"
if run apply 2>/dev/null; then exit 1; fi

diff -u - "$log" <<'EXPECTED'
qdisc add dev wg-test root handle 45: cake bandwidth 45mbit besteffort dual-dsthost
qdisc change dev wg-test root handle 45: cake bandwidth 45mbit besteffort dual-dsthost
qdisc change dev wg-test root handle 45: cake bandwidth 30mbit besteffort dual-dsthost
qdisc del dev wg-test root handle 45: cake
qdisc del dev wg-test root handle 45: cake
EXPECTED
echo "CAKE lifecycle checks passed."
