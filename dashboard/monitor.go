package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"sort"
	"splitvpn-dashboard/internal/health"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Values = health.Values
type check struct {
	at int64
	v  float64
}
type Window struct {
	samples  []check
	run      int
	failed   int64
	baseline float64
}
type Alarm struct {
	id, at int64
	level  int
	peak   float64
}
type Monitor struct {
	cfg               Config
	store             *Store
	mu                sync.RWMutex
	current           Values
	updated           int64
	peers             map[string]*PeerInfo
	routeTS, lastPeer int64
	routeLast         Values
	traffic           health.Traffic
	probes            health.Gauge
	windows           map[string]*Window
	alarms            map[string]Alarm
	last              map[string]Values
	dbErr             atomicError
}

func newMonitor(s *Store, c Config) *Monitor {
	return &Monitor{store: s, cfg: c, current: Values{}, windows: map[string]*Window{}, alarms: map[string]Alarm{}, last: map[string]Values{}}
}
func (m *Monitor) event(ts int64, k string, level int, value float64, detail string) int64 {
	res, e := m.store.db.Exec("insert into events(ts,until,kind,level,peak,details) values(?,?,?,?,?,?)", ts, ts, k, level, value, detail)
	if e != nil {
		log.Print("event: ", e)
		return 0
	}
	id, _ := res.LastInsertId()
	return id
}
func (m *Monitor) alarm(now int64, k string, l int, v float64, detail string) {
	a, ok := m.alarms[k]
	if l == 0 {
		delete(m.alarms, k)
		return
	}
	if !ok || now-a.at > 65 {
		a = Alarm{m.event(now, k, l, v, detail), now, l, v}
	} else {
		a.level = max(l, a.level)
		a.peak = max(a.peak, v)
		a.at = now
		if _, e := m.store.db.Exec("update events set until=?,level=?,peak=? where id=?", now, a.level, a.peak, a.id); e != nil {
			log.Print(e)
		}
	}
	m.alarms[k] = a
}
func (m *Monitor) threshold(now int64, k string, v, warning, critical float64) {
	l := 0
	if v >= warning {
		l = 1
	}
	if v >= critical {
		l = 2
	}
	m.alarm(now, k, l, v, fmt.Sprintf("≥ %g / %g", warning, critical))
}
func (m *Monitor) probe(ts int64, k string, r float64, v Values) {
	w := m.windows[k]
	if w == nil {
		w = &Window{}
		m.windows[k] = w
	}
	pre := "ping." + k + "."
	if r < -1 {
		v[pre+"status"] = -1
		return
	}
	if len(w.samples) > 0 && strings.HasPrefix(k, "client.") && ts-w.samples[len(w.samples)-1].at > 20 {
		*w = Window{}
	}
	if r < 0 {
		if w.run == 0 {
			w.failed = ts
		}
		w.run++
	} else {
		w.run = 0
		v[pre+"rtt"] = r
	}
	w.samples = append(w.samples, check{ts, r})
	for len(w.samples) > 0 && w.samples[0].at <= ts-60 {
		w.samples = w.samples[1:]
	}
	var good []float64
	sum, jitter := 0., 0.
	for _, q := range w.samples {
		if q.v >= 0 {
			if len(good) > 0 {
				jitter += math.Abs(q.v - good[len(good)-1])
			}
			good = append(good, q.v)
			sum += q.v
		}
	}
	client := strings.HasPrefix(k, "client.")
	if client && len(good) == 0 {
		w.run = 0
		w.samples = nil
		v[pre+"status"] = 0
		return
	}
	v[pre+"status"] = 1
	if r < 0 {
		v[pre+"miss"] = 1
		v[pre+"outage"] = float64(ts-w.failed) + 1
	} else {
		v[pre+"miss"] = 0
		v[pre+"outage"] = 0
	}
	v[pre+"run"] = float64(w.run)
	v[pre+"loss"] = 100 * (1 - float64(len(good))/float64(len(w.samples)))
	sparse := strings.Contains(k, "udp") && !strings.HasSuffix(k, "64") && !strings.HasSuffix(k, "1350")
	if !sparse {
		if len(w.samples) >= 10 {
			m.threshold(ts, pre+"loss", v[pre+"loss"], 2, 5)
		}
		m.threshold(ts, pre+"run", float64(w.run), 3, 10)
	}
	if n := len(good); n > 0 {
		sort.Float64s(good)
		v[pre+"avg"] = sum / float64(n)
		v[pre+"max"] = good[n-1]
		v[pre+"p95"] = good[(95*n-1)/100]
		v[pre+"p99"] = good[(99*n-1)/100]
		v[pre+"jitter"] = jitter / float64(max(1, n-1))
		if w.baseline == 0 {
			w.baseline = good[0]
		}
		if r >= 0 && n >= 5 {
			m.threshold(ts, pre+"rise", r-w.baseline, 30, 100)
			w.baseline += .01 * (min(r, w.baseline+20) - w.baseline)
		}
		if n >= 5 {
			m.threshold(ts, pre+"jitter", v[pre+"jitter"], 15, 30)
		}
	}
}
func (m *Monitor) save(ts int64, v Values) error { return m.record(ts, "ru", v) }
func (m *Monitor) record(ts int64, src string, v Values) error {
	for k, x := range v {
		v[k] = math.Round(x*1000) / 1000
	}
	data, e := json.Marshal(v)
	if e != nil {
		return e
	}
	_, e = m.store.db.Exec("insert or replace into recent values(?,?,?)", ts, src, string(data))
	if e == nil && src == "ru" && ts%60 == 0 {
		return m.store.flush()
	}
	return e
}
func (m *Monitor) deltas(k string, x, v Values) {
	old := m.last[k]
	m.last[k] = x
	for name, n := range x {
		if o, ok := old[name]; ok && n >= o {
			if name == "sent" {
				continue
			}
			v[k+"."+name] += n - o
		}
	}
}
func remote(local, peer, dev string, ch chan<- health.Report) {
	tr := &http.Transport{DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(local)}, Control: func(_, _ string, c syscall.RawConn) error { return bindRaw(c, dev) }}).DialContext}
	client := http.Client{Timeout: 1800 * time.Millisecond, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	last := time.Now().Unix() - 1
	for range time.Tick(time.Second) {
		res, e := client.Get("http://" + peer + ":9827/metrics")
		if e != nil {
			continue
		}
		var data []health.Report
		e = json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&data)
		res.Body.Close()
		if e != nil {
			continue
		}
		for _, r := range data {
			if r.TS > last && r.TS >= time.Now().Unix()-10 && r.TS <= time.Now().Unix()+5 {
				last = r.TS
				select {
				case ch <- r:
				default:
				}
			}
		}
	}
}
func (m *Monitor) run() {
	var system health.System
	var tunnel health.Traffic
	wan := health.Env("WAN", "enp3s0")
	wg := health.Env("TUNNEL", "wg0")
	local, peer := health.Env("LOCAL_WG", ""), health.Env("REMOTE_WG", "")
	pub := health.Env("FI_PUBLIC", "")
	capMbps, _ := strconv.ParseFloat(health.Env("RU_MBPS", "50"), 64)
	m.traffic.Watch(m.cfg.WGInterface, "", true)
	ch := make(chan health.Report, 12)
	var u *health.UDP
	if local != "" && peer != "" {
		tunnel.Watch(wg, local, false)
		go remote(local, peer, wg, ch)
	}
	go func() {
		for {
			if e := m.store.rollup(time.Now().Unix()); e != nil {
				log.Print("rollup: ", e)
			}
			time.Sleep(10 * time.Minute)
		}
	}()
	var lastFI int64
	started := time.Now().Unix()
	seen := map[string]int64{}
	for tick := range time.Tick(time.Second) {
		now := tick.Unix()
		if local != "" && peer != "" && u == nil {
			var e error
			u, e = health.StartUDP(wg, local+":9827", peer+":9827")
			if e != nil && now%30 == 0 {
				log.Print(e)
			}
		}
		v := Values{}
		put := func(prefix string, data Values) {
			for k, x := range data {
				v[prefix+"."+k] = x
			}
		}
		for k, r := range m.probes.Drain() {
			m.probe(now, k, r, v)
		}
		m.probes.Probe("ru.internet", wan, health.Env("PING_TARGET", "9.9.9.9"))
		if pub != "" {
			m.probes.Probe("ru.public", wan, pub)
		}
		if peer != "" {
			m.probes.Probe("ru.tunnel", wg, peer)
		}
		if u != nil {
			for k, r := range u.Results.Drain() {
				m.probe(now, "ru."+k, r, v)
			}
			m.deltas("fi_to_ru", u.Counters(), v)
			m.deltas("ru.game", tunnel.Game(), v)
		}
		fi := Values{}
		var fiErr error
		for len(ch) > 0 {
			r := <-ch
			lastFI = now
			fi = Values{}
			for k, n := range r.System {
				fi["fi."+k] = n
			}
			for k, x := range r.Probe {
				if strings.HasPrefix(k, "udp") && (now-started <= 7 || r.TS-started <= 5) {
					continue
				}
				m.probe(r.TS, "fi."+k, x, fi)
			}
			m.deltas("ru_to_fi", r.UDP, fi)
			m.deltas("fi.game", r.Game, fi)
			if x, ok := fi["fi.steal"]; ok {
				m.threshold(r.TS, "fi.steal", x, 5, 15)
			}
			if e := m.record(r.TS, "fi", fi); e != nil {
				fiErr = e
			}
		}
		if peer != "" {
			v["agent"] = 0
			if now-lastFI <= 4 {
				v["agent"] = 1
			}
			if now-started > 5 {
				m.threshold(now, "agent.offline", 1-v["agent"], 1, 1)
			}
		}
		put("ru", system.Read(wan, wg, m.cfg.WGInterface))
		if capMbps > 0 {
			v["ru.load"] = 100 * max(v["ru.wan.rx"], v["ru.wan.tx"]) / capMbps
			m.threshold(now, "ru.load", v["ru.load"], 85, 95)
		}
		if x, ok := v["ru.steal"]; ok {
			m.threshold(now, "ru.steal", x, 5, 15)
		}
		m.threshold(now, "ru.cake.peak", v["ru.cake.peak"], 20, 50)
		m.clients(now, v)
		err := m.save(now, v)
		if err == nil {
			err = fiErr
		}
		for k, n := range fi {
			v[k] = n
		}
		m.dbErr.Set(err)
		if err != nil {
			log.Println("metrics:", err)
		}
		m.mu.Lock()
		for k, n := range v {
			m.current[k] = n
			seen[k] = now
			if strings.HasSuffix(k, ".miss") && n > 0 {
				delete(m.current, strings.TrimSuffix(k, "miss")+"rtt")
			}
		}
		for k, t := range seen {
			ttl := int64(5)
			if strings.HasPrefix(k, "peer.") || strings.HasPrefix(k, "routes.") || strings.HasPrefix(k, "ping.client.") {
				ttl = 22
			}
			if strings.HasPrefix(k, "ping.") && strings.Contains(k, ".udp") {
				ttl = 65
				if strings.Contains(k, "udp64.") || strings.Contains(k, "udp1350.") {
					ttl = 9
				}
			}
			if now-t > ttl || (v["agent"] == 0 && (strings.HasPrefix(k, "fi.") || strings.HasPrefix(k, "ping.fi."))) {
				delete(m.current, k)
				delete(seen, k)
			}
		}
		m.updated = now
		m.mu.Unlock()
		for k, a := range m.alarms {
			if now-a.at > 65 {
				delete(m.alarms, k)
			}
		}
	}
}
