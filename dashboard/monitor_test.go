package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHistoryAndImport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history")
	now := time.Now().Unix()
	if err := os.WriteFile(path, []byte(fmt.Sprintf("{\"ts\":%d,\"peers\":[]}\n", now)), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if len(s.samples) != 1 {
		t.Fatal("missing import")
	}
	m := newMonitor(s, Config{})
	ts := now/60*60 - 15*86400
	for i, x := range []float64{2, 4, 9} {
		if err = m.save(ts+int64(i*8), Values{"probe": x}); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	m.history(rec, httptest.NewRequest("GET", fmt.Sprintf("/api/history?from=%d&to=%d&keys=probe", ts, ts+60), nil))
	if !strings.Contains(rec.Body.String(), ",5,9,15,3]") {
		t.Fatal(rec.Body.String())
	}
	for i := 0; i < 2; i++ {
		if err = s.rollup(now); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	m.history(w, httptest.NewRequest("GET", fmt.Sprintf("/api/history?from=%d&to=%d&keys=probe", ts, ts+60), nil))
	var out struct{ Series map[string][][5]float64 }
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Series["probe"]) != 1 || out.Series["probe"][0] != [5]float64{float64(ts), 5, 9, 15, 3} {
		t.Fatal(w.Body.String())
	}
	for _, ok := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/api/events", strings.NewReader("{\"Note\":\"lag\"}"))
		if ok {
			r.Header.Set("X-SplitVPN", "mark")
		}
		w = httptest.NewRecorder()
		m.events(w, r)
		if (w.Code == 200) != ok {
			t.Fatal(w.Code)
		}
	}
}
func TestProbeStats(t *testing.T) {
	m := newMonitor(nil, Config{})
	v := Values{}
	for i, x := range []float64{10, 15, -1, 20} {
		m.probe(int64(i), "test", x, v)
	}
	if v["ping.test.loss"] != 25 || v["ping.test.p99"] != 20 || v["ping.test.jitter"] != 5 || v["ping.test.run"] != 0 {
		t.Fatal(v)
	}
	v = Values{}
	m.probe(60, "client.test", -1, v)
	if _, ok := v["ping.client.test.loss"]; ok {
		t.Fatal(v)
	}
}
