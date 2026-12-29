package health

import (
	"encoding/binary"
	"golang.org/x/sys/unix"
	"log"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func Bind(c syscall.Conn, name string) error {
	rc, e := c.SyscallConn()
	if e != nil {
		return e
	}
	var cause error
	if e = rc.Control(func(fd uintptr) { cause = unix.BindToDevice(int(fd), name) }); e != nil {
		return e
	}
	return cause
}

// Only inspect IPv4 header fields and port numbers. No packet data is retained.
type Traffic struct {
	mu     sync.Mutex
	game   Values
	byPeer map[string]map[string]uint64
}

func (t *Traffic) Watch(dev, local string, clients bool) {
	go func() {
		for {
			err := t.read(dev, local, clients)
			log.Printf("traffic %s: %v", dev, err)
			time.Sleep(30 * time.Second)
		}
	}()
}
func (t *Traffic) read(dev, local string, clients bool) error {
	nic, err := net.InterfaceByName(dev)
	if err != nil {
		return err
	}
	const proto = unix.ETH_P_ALL << 8
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err = unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: proto, Ifindex: nic.Index}); err != nil {
		return err
	}
	own := net.ParseIP(local).To4()
	ports := map[uint16]bool{}
	for _, p := range strings.Split(Env("GAME_UDP_PORTS", "29503"), ",") {
		n, e := strconv.ParseUint(strings.TrimSpace(p), 10, 16)
		if e == nil {
			ports[uint16(n)] = true
		}
	}
	b := make([]byte, 24)
	for {
		n, sa, e := unix.Recvfrom(fd, b, 0)
		if e == unix.EINTR {
			continue
		}
		if e != nil {
			return e
		}
		if n < 20 || b[0]>>4 != 4 {
			continue
		}
		src := netip.AddrFrom4([4]byte(b[12:16]))
		dst := netip.AddrFrom4([4]byte(b[16:20]))
		if clients {
			if sa.(*unix.SockaddrLinklayer).Pkttype == unix.PACKET_OUTGOING {
				src, dst = dst, src
			}
			t.mu.Lock()
			if t.byPeer == nil {
				t.byPeer = map[string]map[string]uint64{}
			}
			key := src.String()
			if t.byPeer[key] == nil && len(t.byPeer) < 256 {
				t.byPeer[key] = map[string]uint64{}
			}
			m := t.byPeer[key]
			if m != nil && len(m) < 2048 {
				m[dst.String()] += uint64(binary.BigEndian.Uint16(b[2:]))
			}
			t.mu.Unlock()
			continue
		}
		if n < 24 || b[0] != 0x45 || b[9] != 17 || binary.BigEndian.Uint16(b[6:])&8191 != 0 {
			continue
		}
		var dir string
		if own.Equal(src.AsSlice()) && ports[binary.BigEndian.Uint16(b[22:])] {
			dir = "up"
		} else if own.Equal(dst.AsSlice()) && ports[binary.BigEndian.Uint16(b[20:])] {
			dir = "down"
		} else {
			continue
		}
		t.mu.Lock()
		if t.game == nil {
			t.game = Values{}
		}
		t.game[dir]++
		t.mu.Unlock()
	}
}
func (t *Traffic) Game() Values {
	t.mu.Lock()
	defer t.mu.Unlock()
	return Values{"up": t.game["up"], "down": t.game["down"]}
}
func (t *Traffic) Take() map[string]map[string]uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.byPeer
	t.byPeer = nil
	return v
}
