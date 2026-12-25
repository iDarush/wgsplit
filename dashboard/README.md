# SplitVPN dashboard

Small WireGuard client dashboard for the RU server.

It samples `wg show wg1 dump`, stores compact JSONL history for 48 hours, and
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

## Build

```bash
cd dashboard
go build -o splitvpn-dashboard .
```

The service uses only the Go standard library.

## Configure

```bash
sudo mkdir -p /etc/splitvpn /var/lib/splitvpn-dashboard /opt/splitvpn-dashboard
sudo cp dashboard/.env.example /etc/splitvpn/wg-dashboard.env
sudo nano /etc/splitvpn/wg-dashboard.env
```

At minimum change:

```env
LISTEN_ADDR=:8090
BASIC_AUTH_USER=admin
BASIC_AUTH_PASSWORD=change-me
```

Default RU settings:

```env
WG_INTERFACE=wg1
CLIENT_CONFIG_DIR=/etc/wireguard/clients
DATA_FILE=/var/lib/splitvpn-dashboard/samples.jsonl
SAMPLE_INTERVAL=10s
RETENTION=48h
```

Run it manually:

```bash
sudo WG_DASHBOARD_ENV=/etc/splitvpn/wg-dashboard.env ./splitvpn-dashboard
```

Then open:

```text
http://RU_SERVER_IP:8090/
```

## Systemd

```bash
sudo cp dashboard/splitvpn-dashboard.service /etc/systemd/system/
sudo cp dashboard/splitvpn-dashboard /opt/splitvpn-dashboard/splitvpn-dashboard
sudo systemctl daemon-reload
sudo systemctl enable --now splitvpn-dashboard.service
```

The provided unit runs as root so it can execute `wg` without sudo. If you want
to run it as a dedicated user, set `WG_COMMAND=sudo wg` and add a narrow
passwordless sudoers rule for `/usr/bin/wg`.

## Resource use

The sampler runs one `wg show ... dump` command per interval. With the default
10 second interval and a dozen clients, the JSONL file stays small enough for
simple in-memory summaries while retaining two days of history.
