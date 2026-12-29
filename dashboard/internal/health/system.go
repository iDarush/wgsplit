package health

import (
	"context"
	"encoding/json"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Values map[string]float64

func num(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
func file(p string) string { b, _ := os.ReadFile(p); return strings.TrimSpace(string(b)) }
func diff(a, b float64) float64 {
	if a < b {
		return 0
	}
	return a - b
}

type System struct {
	prev Values
	last time.Time
}

func (s *System) Read(wan, wg, client string) Values {
	now := time.Now()
	dt := now.Sub(s.last).Seconds()
	raw := Values{}
	out := Values{}
	delta := func(k string, n float64) float64 {
		raw[k] = n
		if old, ok := s.prev[k]; ok {
			return diff(n, old)
		}
		return 0
	}
	for _, line := range strings.Split(file("/proc/net/dev"), "\n") {
		name, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := map[string]string{wan: "wan", wg: "tunnel", client: "clients"}[strings.TrimSpace(name)]
		f := strings.Fields(v)
		if key == "" || len(f) < 16 {
			continue
		}
		for i, suffix := range map[int]string{0: "rx", 8: "tx", 2: "rxerr", 3: "rxdrop", 10: "txerr", 11: "txdrop"} {
			k := key + "." + suffix
			d := delta(k, num(f[i]))
			if i == 0 || i == 8 {
				d = d * 8 / dt / 1e6
			}
			out[k] = d
		}
	}
	cpu := strings.Fields(file("/proc/stat"))
	if len(cpu) > 8 {
		total := 0.
		for _, v := range cpu[1:9] {
			total += num(v)
		}
		t := delta("ticks", total)
		idle := delta("idle", num(cpu[4])+num(cpu[5]))
		steal := delta("steal", num(cpu[8]))
		if t > 0 {
			out["cpu"] = 100 * (1 - idle/t)
			out["steal"] = 100 * steal / t
		}
	}
	mem := Values{}
	for _, l := range strings.Split(file("/proc/meminfo"), "\n") {
		f := strings.Fields(l)
		if len(f) > 1 {
			mem[f[0]] = num(f[1])
		}
	}
	if mem["MemTotal:"] > 0 {
		out["ram"] = 100 * (1 - mem["MemAvailable:"]/mem["MemTotal:"])
	}
	if max := num(file("/proc/sys/net/netfilter/nf_conntrack_max")); max > 0 {
		out["ct_count"] = num(file("/proc/sys/net/netfilter/nf_conntrack_count"))
		out["ct"] = 100 * out["ct_count"] / max
	}
	for _, l := range strings.Split(file("/proc/net/snmp"), "\n") {
		f := strings.Fields(l)
		if len(f) > 6 && f[0] == "Udp:" && f[1] != "InDatagrams" {
			out["udp_errors"] = delta("udp_errors", num(f[3])+num(f[6]))
		}
	}
	if client != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		b, err := exec.CommandContext(ctx, "tc", "-s", "-j", "qdisc", "show", "dev", client).Output()
		var qs []struct {
			Kind                    string
			Packets, Drops, Backlog float64
			Options                 struct{ Bandwidth float64 }
			Tins                    []map[string]float64
		}
		if err == nil && json.Unmarshal(b, &qs) == nil && len(qs) > 0 {
			out["cake.active"] = 0
			for _, q := range qs {
				if q.Kind != "cake" {
					continue
				}
				out["cake.active"] = 1
				out["cake.limit"] = q.Options.Bandwidth * 8 / 1e6
				out["cake.backlog"] = q.Backlog
				d := delta("drops", q.Drops)
				p := delta("packets", q.Packets)
				out["cake.drops"] = d
				out["cake.sent"] = p
				out["cake.loss"] = 100 * d / math.Max(1, d+p)
				for _, t := range q.Tins {
					out["cake.peak"] = math.Max(out["cake.peak"], t["peak_delay_us"]/1000)
					out["cake.avg"] = math.Max(out["cake.avg"], t["avg_delay_us"]/1000)
					out["cake.flows"] += t["sparse_flows"] + t["bulk_flows"] + t["unresponsive_flows"]
				}
			}
		}
	}
	s.last = now
	s.prev = raw
	return out
}

var pingTime = regexp.MustCompile("time[=<]([0-9.]+)")

// -1 denotes a timeout, -2 a local probe error.
func Ping(device, addr string) float64 {
	if _, err := netip.ParseAddr(addr); err != nil {
		return -2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2300*time.Millisecond)
	defer cancel()
	args := []string{"-4", "-n", "-c", "1", "-W", "2"}
	if device != "" {
		args = append(args, "-I", device)
	}
	cmd := exec.CommandContext(ctx, "ping", append(args, addr)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	b, err := cmd.Output()
	if m := pingTime.FindSubmatch(b); len(m) > 0 {
		return num(string(m[1]))
	}
	if e, ok := err.(*exec.ExitError); ok && e.ExitCode() == 1 {
		return -1
	}
	return -2
}

type Gauge struct {
	mu    sync.Mutex
	queue map[string][]float64
}

func (g *Gauge) Put(k string, v float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.queue == nil {
		g.queue = map[string][]float64{}
	}
	if len(g.queue[k]) < 8 {
		g.queue[k] = append(g.queue[k], v)
	}
}
func (g *Gauge) Drain() Values {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := Values{}
	for k, q := range g.queue {
		out[k] = q[0]
		if len(q) == 1 {
			delete(g.queue, k)
		} else {
			g.queue[k] = q[1:]
		}
	}
	return out
}
func (g *Gauge) Probe(k, dev, ip string) {
	go func() {
		// Release in send order even when a timeout overlaps a fast reply.
		start := time.Now()
		v := Ping(dev, ip)
		time.Sleep(time.Until(start.Add(2400 * time.Millisecond)))
		g.Put(k, v)
	}()
}
