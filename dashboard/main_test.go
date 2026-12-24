package main

import (
	"testing"
	"time"
)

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
