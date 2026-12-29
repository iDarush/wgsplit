# SplitVPN dashboard

Small WireGuard client dashboard for the RU server.

It samples `wg show wg1 dump`, stores client readings in SQLite for 48 hours, and
serves a basic-auth protected web UI with these windows:

- 5 minutes
- 20 minutes
- 1 hour
- 4 hours
- 24 hours
- 48 hours

For every client peer it shows current and average upload/download rates,
transferred bytes inside the selected window, online uptime, last handshake age, endpoint, and
reconnect-like events. A reconnect event is counted when a peer returns from
offline to online or when its endpoint changes while online.

Windows end at the latest sample. When the start falls between readings,
traffic in that interval is prorated to the nearest byte assuming uniform flow.
Two extra sampling intervals are retained to cover this boundary.
Current rates use the last interval. Average rates use the sum of nonnegative
counter changes in bits divided by the time between the peer's first and last
samples in the window. Hover over an average to see the observed duration.
Rows default to descending combined average speed. Click the current speed,
average speed or traffic header to sort by download plus upload. Click again
to reverse the order. Bars always show combined average speed relative to the busiest peer.

## Monitoring deployment

Build from the repository root with Go 1.24.2 on Linux or cross-compile for the server architecture.

```bash
(cd dashboard && go test ./... && export CGO_ENABLED=0 GOOS=linux GOARCH=amd64 &&
 go build -trimpath -ldflags '-s -w' -o dist/splitvpn-agent ./cmd/splitvpn-agent &&
 go build -trimpath -ldflags '-s -w' -o dist/splitvpn-dashboard .)
```

Transfer the matching binary under dashboard/dist, templates, units and installer to each machine with the same relative paths. Use LF endings. Install iproute2, iputils-ping, WireGuard tools, nftables and systemd. Synchronize clocks. Check WAN, tunnel IPs and game ports in the example files first.

On FI run `sudo bash scripts/install-agent-fi.sh`. The unprivileged agent has CAP_NET_RAW and exposes only GET /metrics and UDP probes on wg0 port 9827 to the configured RU tunnel peer. Permit these inside the tunnel. No public listener or remote command endpoint is required.

On RU create /etc/splitvpn/wg-dashboard.env from dashboard/.env.example with mode 600 on first installation. Set unique credentials and restrict access to the VPN or use a TLS reverse proxy. The dashboard uses HTTP Basic authentication and includes sensitive network metadata. Keep the existing file on upgrades.

```bash
sudo FI_PUBLIC="$FI_PUBLIC" bash scripts/install-dashboard-ru.sh
sudo systemctl is-active splitvpn-dashboard splitvpn-observe
sudo nft list table ip splitvpn_observe
```

Set FI_PUBLIC to the public IPv4 of FI for a direct ICMP comparison. Installers save existing files under /var/backups, preserve environment files and enable monitoring on boot. On subsequent edits change /etc/splitvpn/monitor.env on RU and /etc/splitvpn/agent.env on FI and restart the corresponding services. Restart splitvpn-observe after changes to WAN addresses or a firewall reload that removes its table. It adds only IPv4 counters. It never sets marks or modifies routing, NAT, WireGuard or CAKE. RU runs as root for wg, conntrack, nft, tc and packet headers.

## Storage and interpretation

The first startup imports DATA_FILE once in a transaction. Keep the original JSONL for rollback. The live WAL database is DATA_FILE.sqlite. Back up with SQLite's backup API or stop the dashboard before copying the database and WAL. To roll back, stop the relevant services and restore the matching executable, units, environment and data from the same backup, reload systemd and start the previous services. Stop splitvpn-observe to remove its dedicated table.

Client table history retains 48 hours plus two boundary intervals. New graphs start on deployment. System metrics are sampled each second, peer rates and route counters every 10 seconds by default. Recent rows enter SQLite immediately and are indexed in batches. Resolution changes from seconds to 10 seconds after 48 hours, then to minutes after 14 days. Metrics expire after 90 days and events after 180 days. Aggregates preserve sums, counts and maxima. Check free disk space as the database grows.

ICMP probes use PING_TARGET and the configured interfaces. Active clients are probed every five seconds. A device may ignore ICMP. Percentiles use successful replies in the trailing minute. Probe results appear with a few seconds of delay to preserve order. UDP payload sizes are 64 bytes every second, 1350 every five seconds and 512, 1200, 1252 and 1392 each minute. Echo timeouts include both directions. Sequence gaps are confirmed after 16 positions. Restarts and gaps above 128 reset the sequence window. A sustained outage may only appear as timeouts. FI retains five reports in memory during short interruptions.

GAME_UDP_PORTS is a comma-separated list on both hosts. The default 29503 tracks aggregate WoW traffic through wg0. AF_PACKET inspects IPv4 headers and ports. No packet content is stored. The top five remote IPs per client are held in memory for the latest interval. Compare game counts across several intervals because clocks, capture drops and boundaries affect totals. NAT mismatch events count established packets leaving an interface inconsistent with the translated address. They cannot detect every route change.

Use the incident tab to inspect up to 500 recent events or click an event to zoom. Opt-in browser notifications require an open dashboard and a secure context for native notifications. HTTP falls back to a tab indicator. The lag button writes an authenticated local event.
