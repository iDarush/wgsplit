package health

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Report struct {
	TS                       int64
	System, Probe, UDP, Game Values
}
type Agent struct {
	mu      sync.Mutex
	reports []Report
	peer    string
}

func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if host != a.peer || r.Method != "GET" || r.URL.Path != "/metrics" {
		http.NotFound(w, r)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	json.NewEncoder(w).Encode(a.reports)
}
func RunAgent() error {
	local, peer, dev := Env("LOCAL_WG", ""), Env("REMOTE_WG", ""), Env("TUNNEL", "wg0")
	if strings.Contains(local, ":") {
		return fmt.Errorf("IPv4 required")
	}
	u, err := StartUDP(dev, local+":9827", peer+":9827")
	if err != nil {
		return err
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP(local), Port: 9827})
	if err != nil {
		return err
	}
	defer ln.Close()
	if err = Bind(ln, dev); err != nil {
		return err
	}
	a := &Agent{peer: peer}
	var traffic Traffic
	traffic.Watch(dev, peer, false)
	go func() {
		var s System
		var g Gauge
		wan := Env("WAN", "eth0")
		for now := range time.Tick(time.Second) {
			g.Probe("internet", wan, Env("PING_TARGET", "9.9.9.9"))
			g.Probe("tunnel", dev, peer)
			v := Report{now.Unix(), s.Read(wan, dev, ""), g.Drain(), u.Counters(), traffic.Game()}
			for k, n := range u.Results.Drain() {
				v.Probe[k] = n
			}
			a.mu.Lock()
			a.reports = append(a.reports, v)
			if len(a.reports) > 5 {
				a.reports = a.reports[1:]
			}
			a.mu.Unlock()
		}
	}()
	srv := http.Server{Handler: a, ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 4096}
	return srv.Serve(ln)
}
