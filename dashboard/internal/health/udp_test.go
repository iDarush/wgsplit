package health

import (
	"net/http/httptest"
	"testing"
)

func TestUDPSequence(t *testing.T) {
	var x tracker
	for _, n := range []uint64{1, 3, 2, 2, 5} {
		x.receive(n)
	}
	if x.lost != 0 || x.duplicate != 1 || x.reorder != 1 {
		t.Fatal(x)
	}
	for n := uint64(6); n <= 20; n++ {
		x.receive(n)
	}
	if x.lost != 1 || x.received != 19 {
		t.Fatal(x)
	}
	var g Gauge
	g.Put("k", -1)
	g.Put("k", 1)
	if g.Drain()["k"] != -1 || g.Drain()["k"] != 1 {
		t.Fatal("missing timeout")
	}
}
func TestAgentOnlyPeer(t *testing.T) {
	a := Agent{peer: "10.1.1.1"}
	for _, host := range []string{"10.1.1.1", "10.1.1.2"} {
		r := httptest.NewRequest("GET", "/metrics", nil)
		r.RemoteAddr = host + ":1234"
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if (w.Code == 200) != (host == a.peer) {
			t.Fatal(w.Code)
		}
	}
}
