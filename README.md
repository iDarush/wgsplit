# WireGuard RU split routing

This package configures a RU VPS that accepts clients on `wg1`, sends most
forwarded traffic to an upstream WireGuard tunnel on `wg0`, and sends traffic
classified as RU to the public interface `dev0`.

The classification has two sources:

- DNS answers for `.ru` domains resolved by local `dnsmasq`.
- RU IPv4 prefixes downloaded into an `nftables` set.

DNS upstream traffic is pinned to `wg0` so the VPS provider DNS path on `dev0`
cannot poison answers used for routing decisions.

## Files

- `splitvpn.env.example` - copy to `/etc/splitvpn/splitvpn.env` and edit.
- `templates/splitvpn.nft.tmpl` - nftables template.
- [Доступ между выбранными пирами и RustDesk](docs/peer-access.md)
- `scripts/install.sh` - copies files to `/opt/splitvpn` and `/etc/splitvpn`.
- `scripts/install-packages-ubuntu.sh` - installs Ubuntu package dependencies.
- `scripts/ensure-wireguard-configs.sh` - creates missing `wg0.conf`/`wg1.conf` from env.
- `scripts/apply.sh` - renders configs, applies CAKE, routes, rules, nftables, dnsmasq.
- `scripts/cake.sh` - manages the shared client download queue on `WG_IN_IF`.
- `scripts/update-ru-geoip.sh` - downloads RU IPv4 CIDRs and loads the nft set.
- `scripts/update-manual-rules.sh` - loads manual force-RU and force-FI IP/CIDR overrides.
- `scripts/check-domain-egress.sh` - explains the expected egress path for a domain.
- `scripts/status.sh` - prints current policy routing and nft set status.
- `scripts/remove.sh` - removes runtime rules created by this package.
- `scripts/verify-render-local.sh` - verifies template rendering without root.
- `systemd/*.service`, `systemd/*.timer` - optional boot and daily GeoIP update.
- `docs/pitfalls.md` - non-obvious implementation notes and troubleshooting hints.
- `dashboard/` - optional basic-auth web dashboard for per-client WireGuard
  traffic and reconnect history on the RU server.

## Install on the VPS

Copy this directory to the VPS, then run:

```bash
cd wireguard-split-ru
sudo bash scripts/install-packages-ubuntu.sh
sudo bash scripts/install.sh
sudo nano /etc/splitvpn/splitvpn.env
sudo bash /opt/splitvpn/scripts/ensure-wireguard-configs.sh
sudo systemctl enable --now wg-quick@wg0.service wg-quick@wg1.service splitvpn.service
sudo bash /opt/splitvpn/scripts/update-ru-geoip.sh
sudo systemctl enable --now splitvpn-geoip.timer
sudo /opt/splitvpn/scripts/status.sh
```

`ensure-wireguard-configs.sh` never overwrites existing WireGuard configs. If
`wg1.conf` is missing and `WG1_PRIVATE_KEY` is empty, it generates a new server
private key locally and prints the public key. `wg0.conf` is generated only when
the FI peer data and RU private key are present in `/etc/splitvpn/splitvpn.env`.

The installer orders `wg1` after `wg0`. Enabling `splitvpn.service` applies
routing, masquerading and CAKE after both interfaces start and reapplies them
when systemd restarts `wg-quick@wg1.service`. The timer refreshes GeoIP nightly
at 04:20 local time with up to 30 minutes of randomized delay.

## CAKE download shaping

New installations set `CAKE_DOWN_MBIT=45` in `/etc/splitvpn/splitvpn.env`.
This is the total download budget in Mbit/s for all clients on `WG_IN_IF`
(`wg1` by default), including traffic from both RU and FI. CAKE uses
`besteffort dual-dsthost` to share capacity by destination IP and then by
flow. Uploads are unaffected. Choose a positive integer below the sustained
link speed. Set it to `0` to disable shaping and remove the managed queue.

`iproute2` provides `tc`. The running kernel must support `sch_cake` for
shaping. If unavailable, install the matching kernel modules or set the
limit to zero before starting SplitVPN. A CAKE setup error stops `apply.sh`
before it replaces routing and NAT rules.

For an upgrade, rerun `sudo bash scripts/install.sh` and add
`CAKE_DOWN_MBIT=45` to the existing env file. Without this setting the
installer preserves the previous queue behavior.

SplitVPN manages only the root CAKE queue with handle `45:`. If a temporary
manual CAKE queue is still running, first inspect it with
`sudo tc -s qdisc show dev wg1`. Remove it with `sudo tc qdisc del dev wg1 root`
only after confirming it is the temporary test queue, before enabling the
service. Other custom root queues must be resolved manually.

On upgrade, run `sudo systemctl enable --now splitvpn.service` again to
refresh the systemd links. If the service was already active or you later
edit the rate, apply just the queue and verify the result:

```bash
sudo /opt/splitvpn/scripts/cake.sh apply
sudo tc -s qdisc show dev wg1
```

With the defaults, look for `cake 45:`, `bandwidth 45Mbit`, `besteffort`
and `dual-dsthost`. Stopping SplitVPN removes its managed queue.

## Manual overrides

Edit these files on the VPS:

```bash
sudo nano /etc/splitvpn/force-ru.txt
sudo nano /etc/splitvpn/force-fi.txt
```

Each line may be a domain, wildcard domain, IPv4 address, or IPv4 CIDR:

```text
# comments are allowed
example.com
*.example.com
203.0.113.10
203.0.113.0/24
```

Priority is:

```text
force-fi.txt > force-ru.txt > .ru DNS classification > RU GeoIP > default FI
```

After editing, apply changes:

```bash
sudo /opt/splitvpn/scripts/apply.sh
```

Domain entries take effect as clients resolve them through the VPS dnsmasq.
IP/CIDR entries take effect immediately when `apply.sh` loads nftables sets.

## Domain egress check

On the VPS:

```bash
sudo /opt/splitvpn/scripts/check-domain-egress.sh vk.com
```

From Windows, use the optional helper in `examples/check-domain-egress.ps1`:

```powershell
.\check-domain-egress.ps1 vk.com
```

The checker shows resolved IPv4 addresses, the matching rule reason, expected
egress path, and the route selected by policy routing.

## Important assumptions

- Client ingress interface is `wg1`.
- FI egress tunnel is `wg0`.
- RU direct egress is `dev0`.
- IPv4 forwarding is required and enabled by `apply.sh`.
- Ubuntu 22.04 `dnsmasq` is supported through the `ipset` fallback because its
  package is commonly built with `ipset no-nftset`.
- IPv6 is not configured here. Disable IPv6 for VPN clients or add matching
  IPv6 sets/routes before advertising IPv6 to clients.
- Clients should use the VPS DNS address on `wg1`. UDP/TCP port 53 from clients
  is redirected locally by default, but DoH/DoT cannot be transparently
  classified as `.ru`.

## Safety notes

Run this from an SSH session that has out-of-band recovery available. The
scripts avoid changing WireGuard peer configs and run `nft -c` before loading
the firewall, but firewall and routing changes can still disconnect a VPS if
interface names or gateways are wrong.

If `dnsmasq` cannot bind to port 53, check `systemd-resolved`:

```bash
sudo ss -lntup 'sport = :53'
```

Either make `dnsmasq` listen only on the WireGuard address from
`DNS_LISTEN_ADDRESS`, or disable the local stub listener in
`/etc/systemd/resolved.conf`.
