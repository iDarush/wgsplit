package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"splitvpn-dashboard/internal/health"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type raw struct{ syscall.RawConn }

func (r raw) SyscallConn() (syscall.RawConn, error) { return r.RawConn, nil }
func bindRaw(c syscall.RawConn, name string) error  { return health.Bind(raw{c}, name) }

type Event struct {
	ID, Start, End int64
	Kind, Detail   string
	Level          int
	Peak           float64
}

func respond(w http.ResponseWriter, x any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(x)
}
func (m *Monitor) register(mux *http.ServeMux, a *App) {
	mux.HandleFunc("/api/health", a.withAuth(m.live))
	mux.HandleFunc("/api/history", a.withAuth(m.history))
	mux.HandleFunc("/api/events", a.withAuth(m.events))
}
func (m *Monitor) live(w http.ResponseWriter, r *http.Request) {
	m.mu.RLock()
	values, peers, ts := maps.Clone(m.current), m.peers, m.updated
	m.mu.RUnlock()
	respond(w, map[string]any{"ts": ts, "values": values, "peers": peers, "error": m.dbErr.Get(), "ports": health.Env("GAME_UDP_PORTS", "29503")})
}
func period(r *http.Request) (int64, int64, error) {
	a, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	b, _ := strconv.ParseInt(r.URL.Query().Get("to"), 10, 64)
	if b == 0 {
		b = time.Now().Unix()
	}
	if a == 0 {
		a = b - 3600
	}
	if a >= b || a < 0 || b > time.Now().Unix()+60 || b-a > 181*86400 {
		return 0, 0, fmt.Errorf("invalid range")
	}
	return a, b, nil
}
func (m *Monitor) events(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		if r.Header.Get("X-SplitVPN") != "mark" {
			http.Error(w, "forbidden", 403)
			return
		}
		var p struct{ Note string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&p) != nil {
			http.Error(w, "invalid", 400)
			return
		}
		if m.event(time.Now().Unix(), "manual", 0, 0, p.Note) == 0 {
			http.Error(w, "database", 500)
			return
		}
		respond(w, true)
		return
	}
	a, b, e := period(r)
	if e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	rows, e := m.store.db.QueryContext(r.Context(), "select id,ts,until,kind,level,peak,details from events where until>=? and ts<=? order by ts desc,id desc limit 500", a, b)
	if e != nil {
		http.Error(w, "events", 500)
		return
	}
	defer rows.Close()
	list := []Event{}
	for rows.Next() {
		var x Event
		if e = rows.Scan(&x.ID, &x.Start, &x.End, &x.Kind, &x.Level, &x.Peak, &x.Detail); e != nil {
			http.Error(w, "events", 500)
			return
		}
		list = append(list, x)
	}
	if rows.Err() != nil {
		http.Error(w, "events", 500)
		return
	}
	respond(w, list)
}
func (m *Monitor) history(w http.ResponseWriter, r *http.Request) {
	a, b, e := period(r)
	keys := strings.Split(r.URL.Query().Get("keys"), ",")
	if e != nil || len(keys) > 16 || b-a > 90*86400 {
		http.Error(w, "invalid range or keys", 400)
		return
	}
	step := max(int64(1), (b-a+599)/600)
	if a < time.Now().Unix()-2*86400 {
		step = max(step, 10)
	}
	if a < time.Now().Unix()-14*86400 {
		step = max(step, 60)
	}
	// [time, mean, maximum, sum, count]. Missing intervals stay empty.
	data := map[string][][5]float64{}
	for _, k := range keys {
		if len(k) > 120 || strings.ContainsAny(k, "\"\\\x00") {
			http.Error(w, "key", 400)
			return
		}
		rows, e := m.store.db.QueryContext(r.Context(), `select (ts-?)/?*?+?,round(sum(v)/sum(n),4),max(hi),round(sum(v),4),sum(n) from (
select ts,v,hi,n from metrics where id=(select id from keys where name=?) and ts between ? and ?
union all select ts,x,x,1 from (select ts,json_extract(data,?) x from recent where ts between ? and ?) where x is not null
) group by (ts-?)/? order by 1`, a, step, step, a, k, a, b, "$.\""+k+"\"", a, b, a, step)
		if e != nil {
			http.Error(w, "history", 500)
			return
		}
		for rows.Next() {
			var p [5]float64
			if e = rows.Scan(&p[0], &p[1], &p[2], &p[3], &p[4]); e != nil {
				rows.Close()
				http.Error(w, "history", 500)
				return
			}
			data[k] = append(data[k], p)
		}
		rows.Close()
		if rows.Err() != nil {
			http.Error(w, "history", 500)
			return
		}
	}
	respond(w, map[string]any{"from": a, "to": b, "step": step, "series": data})
}
