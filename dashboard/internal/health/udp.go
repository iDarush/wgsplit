package health

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"
)

func Env(k, d string) string {
	if x := os.Getenv(k); x != "" {
		return x
	}
	return d
}

type pending struct {
	at     time.Time
	name   string
	result float64
}
type tracker struct {
	high                               uint64
	seen                               uint64
	span                               uint
	lost, duplicate, reorder, received float64
}

func (t *tracker) receive(seq uint64) {
	if seq == 0 {
		return
	}
	if seq > t.high {
		gap := seq - t.high
		if t.high == 0 || gap > 128 {
			t.span = 1
			t.seen = 1
		} else {
			for i := uint64(0); i < gap; i++ {
				if t.span == 16 {
					if t.seen&(1<<15) == 0 {
						t.lost++
					}
				} else {
					t.span++
				}
				t.seen <<= 1
			}
			t.seen |= 1
		}
		t.high = seq
	} else {
		d := t.high - seq
		if d >= uint64(t.span) || t.seen&(1<<d) != 0 {
			t.duplicate++
			return
		}
		t.seen |= 1 << d
		t.reorder++
	}
	t.received++
}

type UDP struct {
	mu              sync.Mutex
	conn            *net.UDPConn
	peer            netip.AddrPort
	id, seq, remote uint64
	rx              tracker
	wait            map[uint64]pending
	Results         Gauge
}

func StartUDP(dev, local, peer string) (*UDP, error) {
	a, e := netip.ParseAddrPort(local)
	if e != nil {
		return nil, e
	}
	b, e := netip.ParseAddrPort(peer)
	if e != nil {
		return nil, e
	}
	if !a.Addr().IsPrivate() || !b.Addr().IsPrivate() || dev == "" {
		return nil, fmt.Errorf("require private tunnel addresses and interface")
	}
	c, e := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(a))
	if e != nil {
		return nil, e
	}
	if e = Bind(c, dev); e != nil {
		c.Close()
		return nil, e
	}
	var id [8]byte
	rand.Read(id[:])
	u := &UDP{conn: c, peer: b, id: binary.BigEndian.Uint64(id[:]), wait: map[uint64]pending{}}
	go u.read()
	go u.loop()
	return u, nil
}
func (u *UDP) read() {
	buf := make([]byte, 1500)
	for {
		n, from, e := u.conn.ReadFromUDPAddrPort(buf)
		if e != nil {
			log.Print("udp: ", e)
			return
		}
		if from != u.peer || n < 32 || n > 1392 || string(buf[:4]) != "SPM1" {
			continue
		}
		id := binary.BigEndian.Uint64(buf[8:])
		seq := binary.BigEndian.Uint64(buf[16:])
		u.mu.Lock()
		if buf[4] == 0 {
			if u.remote != id {
				u.remote = id
				u.rx = tracker{}
			}
			u.rx.receive(seq)
			buf[4] = 1
			u.conn.WriteToUDPAddrPort(buf[:n], from)
		} else if buf[4] == 1 && id == u.id {
			if p, ok := u.wait[seq]; ok && time.Since(p.at) <= 2500*time.Millisecond {
				if p.result < 0 {
					p.result = time.Since(p.at).Seconds() * 1000
					u.wait[seq] = p
				}
			}
		}
		u.mu.Unlock()
	}
}
func (u *UDP) send(name string, n int) {
	b := make([]byte, n)
	copy(b, "SPM1")
	u.seq++
	binary.BigEndian.PutUint64(b[8:], u.id)
	binary.BigEndian.PutUint64(b[16:], u.seq)
	u.wait[u.seq] = pending{time.Now(), name, -1}
	if _, e := u.conn.WriteToUDPAddrPort(b, u.peer); e != nil {
		u.wait[u.seq] = pending{time.Now(), name, -2}
	}
}
func (u *UDP) loop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for now := range tick.C {
		u.mu.Lock()
		for seq, p := range u.wait {
			if now.Sub(p.at) > 2500*time.Millisecond {
				delete(u.wait, seq)
				u.Results.Put(p.name, p.result)
			}
		}
		u.send("udp64", 64)
		if now.Unix()%5 == 0 {
			u.send("udp1350", 1350)
		}
		if now.Unix()%60 == 0 {
			for _, n := range []int{512, 1200, 1252, 1392} {
				u.send(fmt.Sprintf("udp%d", n), n)
			}
		}
		u.mu.Unlock()
	}
}
func (u *UDP) Counters() Values {
	u.mu.Lock()
	defer u.mu.Unlock()
	return Values{"lost": u.rx.lost, "received": u.rx.received, "duplicate": u.rx.duplicate, "reorder": u.rx.reorder, "sent": float64(u.seq)}
}
