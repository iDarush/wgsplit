package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"sort"
	"strings"
	"time"
)

type Destination struct {
	IP    string
	Bytes uint64
}
type PeerInfo struct {
	TCP, UDP int
	Top      []Destination
}

func (m *Monitor) routes(now int64, v Values, peers map[string]*PeerInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	b, e := exec.CommandContext(ctx, "nft", "-j", "list", "table", "ip", "splitvpn_observe").Output()
	if e != nil {
		v["routes.active"] = 0
		return
	}
	var data struct {
		Nftables []struct {
			Set struct {
				Name string
				Elem []struct {
					Elem struct {
						Val     json.RawMessage
						Counter struct{ Packets, Bytes float64 }
					}
				}
			}
		}
	}
	if json.Unmarshal(b, &data) != nil {
		return
	}
	v["routes.active"] = 1
	cur := Values{}
	for ip := range peers {
		for _, k := range []string{"ru_up", "ru_down", "fi_up", "fi_down", "switch"} {
			v["peer."+ip+"."+k] = 0
		}
	}
	v["routes.switch"] = 0
	for _, item := range data.Nftables {
		s := item.Set
		for _, element := range s.Elem {
			x := element.Elem
			var ip string
			if json.Unmarshal(x.Val, &ip) == nil {
				if peers[ip] == nil {
					continue
				}
				key := "peer." + ip + "." + s.Name
				cur[key] = x.Counter.Bytes
				if old, ok := m.routeLast[key]; ok && cur[key] >= old {
					v[key] = (cur[key] - old) * 8e-6 / float64(max(1, now-m.routeTS))
				}
				continue
			}
			var pair struct{ Concat []string }
			if json.Unmarshal(x.Val, &pair) != nil || len(pair.Concat) != 2 {
				continue
			}
			ip = pair.Concat[0]
			dst := pair.Concat[1]
			key := s.Name + ip + "/" + dst
			cur[key] = x.Counter.Packets
			if m.routeLast == nil {
				continue
			}
			n := cur[key] - m.routeLast[key]
			if n < 0 {
				n = cur[key]
			}
			if n > 0 {
				v["routes.switch"] += n
				if peers[ip] != nil {
					v["peer."+ip+".switch"] += n
				}
				m.alarm(now, "route "+ip+" "+s.Name+" "+dst, 2, n, "NAT / "+s.Name)
			}
		}
	}
	m.routeLast = cur
	m.routeTS = now
}
func (m *Monitor) clients(now int64, v Values) {
	m.store.mu.RLock()
	var latest, prev Sample
	n := len(m.store.samples)
	if n > 0 {
		latest = m.store.samples[n-1]
	}
	if n > 1 {
		prev = m.store.samples[n-2]
	}
	m.store.mu.RUnlock()
	peers := map[string]*PeerInfo{}
	names := map[string]string{}
	for _, p := range latest.Peers {
		ip := strings.Split(p.AllowedIP, "/")[0]
		peers[ip] = &PeerInfo{}
		names[p.PublicKey] = ip
		if p.Online && now-latest.Timestamp < 30 && now%5 == 0 {
			m.probes.Probe("client."+ip, m.cfg.WGInterface, ip)
		}
	}
	if latest.Timestamp != m.lastPeer && latest.Timestamp > prev.Timestamp && prev.Timestamp > 0 {
		old := map[string]PeerSample{}
		for _, p := range prev.Peers {
			old[p.PublicKey] = p
		}
		for _, p := range latest.Peers {
			a, ok := old[p.PublicKey]
			if !ok {
				continue
			}
			k := "peer." + names[p.PublicKey] + "."
			dt := float64(latest.Timestamp - prev.Timestamp)
			v[k+"rx"] = max(0, float64(p.TxBytes)-float64(a.TxBytes)) * 8e-6 / dt
			v[k+"tx"] = max(0, float64(p.RxBytes)-float64(a.RxBytes)) * 8e-6 / dt
			if a.Endpoint != p.Endpoint || a.Online != p.Online {
				detail := "offline"
				if p.Online {
					detail = "online"
				}
				if a.Endpoint != p.Endpoint {
					detail += " · смена endpoint"
				}
				m.event(now, k+"status", 0, 0, detail)
			}
		}
		m.lastPeer = latest.Timestamp
	}
	if now%10 != 0 && m.peers != nil {
		return
	}
	v["routes.conntrack"] = 1
	if connections(peers) != nil {
		v["routes.conntrack"] = 0
	}
	m.routes(now, v, peers)
	byIP := m.traffic.Take()
	for ip, p := range peers {
		k := "peer." + ip + "."
		if v["routes.conntrack"] == 1 {
			v[k+"tcp"] = float64(p.TCP)
			v[k+"udp"] = float64(p.UDP)
		}
		for addr, count := range byIP[ip] {
			p.Top = append(p.Top, Destination{addr, count})
		}
		sort.Slice(p.Top, func(i, j int) bool { return p.Top[i].Bytes > p.Top[j].Bytes })
		if len(p.Top) > 5 {
			p.Top = p.Top[:5]
		}
	}
	m.mu.Lock()
	m.peers = peers
	m.mu.Unlock()
}
