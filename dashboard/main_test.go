package main

import (
	"testing"
	"time"
)

func TestWindowRates(t *testing.T) {
	const end = 200000
	store := &Store{}
	for ts := end - 172810; ts <= end; ts += 10 {
		// A burst in the last interval and steady traffic in the other direction.
		var burst uint64
		if ts == end {
			burst = 2000
		}
		store.samples = append(store.samples, Sample{Timestamp: int64(ts), Peers: []PeerSample{
			{PublicKey: "burst", TxBytes: burst},
			{PublicKey: "steady", RxBytes: uint64(ts) * 10},
		}})
	}
	for _, w := range windows {
		s := store.SnapshotWindow(w.Seconds)
		if int64(len(s)) != w.Seconds/10+1 || s[0].Timestamp != end-w.Seconds {
			t.Fatalf("%s: wrong boundary, %d samples", w.Label, len(s))
		}
		c := summarizeClients(s, time.Unix(end+9, 0), time.Duration(w.Seconds)*time.Second)
		if len(c) != 2 || c[0].PublicKey != "steady" || c[0].UploadBps != 80 ||
			c[0].UploadBytes != uint64(w.Seconds)*10 || c[1].CurrentDownBps != 1600 ||
			c[1].DownloadBps != 16000/float64(w.Seconds) || c[1].ObservedSeconds != w.Seconds {
			t.Fatalf("%s: incorrect rates or order: %+v", w.Label, c)
		}
	}
}

func TestShiftedSamplingBoundary(t *testing.T) {
	store := &Store{samples: []Sample{
		{Timestamp: 98, Peers: []PeerSample{{PublicKey: "a"}, {PublicKey: "gone"}}},
		{Timestamp: 108, Peers: []PeerSample{{PublicKey: "a", Online: true, TxBytes: 100, RxBytes: 50}}},
		{Timestamp: 400, Peers: []PeerSample{{PublicKey: "a", Online: true, TxBytes: 3020, RxBytes: 50}}},
	}}
	c := summarizeClients(store.SnapshotWindow(300), time.Unix(409, 0), 5*time.Minute)
	if len(c) != 1 || c[0].ObservedSeconds != 300 || c[0].DownloadBytes != 3000 ||
		c[0].DownloadBps != 80 || c[0].UploadBytes != 40 || c[0].CurrentUpBps != 0 ||
		c[0].UptimePercent != 100 || c[0].Reconnects != 0 {
		t.Fatalf("incorrect boundary: %+v", c)
	}
}

func TestPartialWindow(t *testing.T) {
	store := &Store{}
	if len(store.SnapshotWindow(300)) != 0 {
		t.Fatal("expected empty window")
	}
	store.samples = []Sample{
		{Timestamp: 100},
		{Timestamp: 115, Peers: []PeerSample{{PublicKey: "new", TxBytes: 100}}},
		{Timestamp: 140, Peers: []PeerSample{{PublicKey: "new", TxBytes: 150}, {PublicKey: "single"}}},
	}
	c := summarizeClients(store.SnapshotWindow(300), time.Unix(143, 0), 5*time.Minute)
	if len(c) != 2 || c[0].ObservedSeconds != 25 || c[0].DownloadBps != 16 || c[1].DownloadBps != 0 {
		t.Fatalf("incorrect partial history: %+v", c)
	}
}

func TestPresentPeerKeepsCurrentRates(t *testing.T) {
	samples := []Sample{
		{Timestamp: 100, Peers: []PeerSample{{PublicKey: "active", Online: true, RxBytes: 100, TxBytes: 200}}},
		{Timestamp: 110, Peers: []PeerSample{{PublicKey: "active", Online: true, RxBytes: 300, TxBytes: 600}}},
	}
	clients := summarizeClients(samples, time.Unix(110, 0), 5*time.Minute)
	if len(clients) != 1 || !clients[0].Online || clients[0].CurrentUpBps != 160 || clients[0].CurrentDownBps != 320 {
		t.Fatalf("active peer rates changed: %+v", clients)
	}
}

func TestRemovedPeerIsOfflineWithHistory(t *testing.T) {
	for _, emptyLatest := range []bool{false, true} {
		samples := []Sample{
			{Timestamp: 100, Peers: []PeerSample{{PublicKey: "removed", Online: true, RxBytes: 100, TxBytes: 200}}},
			{Timestamp: 110, Peers: []PeerSample{{PublicKey: "removed", Online: true, RxBytes: 300, TxBytes: 600}}},
			{Timestamp: 120},
		}
		if !emptyLatest {
			samples[2].Peers = []PeerSample{{PublicKey: "active", Online: true}}
		}
		clients := summarizeClients(samples, time.Unix(120, 0), 5*time.Minute)
		found := false
		for _, c := range clients {
			if c.PublicKey == "active" && !c.Online {
				t.Fatal("active peer marked offline")
			}
			if c.PublicKey != "removed" {
				continue
			}
			found = true
			if c.Online || c.CurrentUpBps != 0 || c.CurrentDownBps != 0 {
				t.Errorf("removed peer has live status: online=%v up=%v down=%v", c.Online, c.CurrentUpBps, c.CurrentDownBps)
			}
			if c.UploadBytes != 200 || c.DownloadBytes != 400 || c.LastSeenAt != 110 || c.UptimePercent != 100 {
				t.Errorf("history changed: %+v", c)
			}
		}
		if !found {
			t.Fatal("removed peer history missing")
		}
	}
}
