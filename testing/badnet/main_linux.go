// Command badnet is a bad network for tests: a small software switch between Linux network namespaces, whose links can be
// made slow, far away, lossy or cut while programs talk over them. It does what tc's netem does, for kernels without it.
//
//	badnet ctl=10.77.0.1 node1=10.77.0.2 ...
//
// Every argument is a namespace that exists already (ip netns add) and its address in 10.77.0.0/24. Links are changed by
// JSON lines on standard input, each answered with "ok" or an error; a and b may be "*":
//
//	{"a":"ctl","b":"node1","delay_ms":50,"jitter_ms":20,"loss":2,"kbit":5000,"cut":false}
//
// delay_ms and jitter_ms are one way, loss is in percent, and each direction has its own kbit and its own queue, which holds
// queue_ms (200 when it is left out) of traffic. Packets stay in order. A cut link drops everything without telling anyone, like
// a pulled cable further away. Linux and root only; used by testing/badnet_drill.py.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type quality struct {
	A        string  `json:"a"`
	B        string  `json:"b"`
	DelayMs  float64 `json:"delay_ms"`
	JitterMs float64 `json:"jitter_ms"`
	Loss     float64 `json:"loss"`
	Kbit     float64 `json:"kbit"`
	QueueMs  float64 `json:"queue_ms"`
	Cut      bool    `json:"cut"`
}

type packet struct {
	b  []byte
	at time.Time
}

// link is one direction between two hosts.
type link struct {
	mu   sync.Mutex
	q    quality
	free time.Time // when the last packet has left the slow line
	last time.Time // arrival time of the last packet: the next one never overtakes it
	out  chan packet
	fd   int
}

func (l *link) carry(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	q := l.q
	if q.Cut || q.Loss > 0 && rand.Float64()*100 < q.Loss {
		return
	}
	now := time.Now()
	at := now
	if q.Kbit > 0 {
		at = later(at, l.free)
		if at.Sub(now) > ms(q.QueueMs) {
			return // the queue is full
		}
		at = at.Add(ms(float64(len(p)) * 8 / q.Kbit))
		l.free = at
	}
	at = at.Add(ms(q.DelayMs + q.JitterMs*rand.Float64()))
	at = later(at, l.last)
	l.last = at
	select {
	case l.out <- packet{append([]byte(nil), p...), at}:
	default: // more packets on their way than any real link holds
	}
}

func (l *link) run() {
	for p := range l.out {
		if d := time.Until(p.at); d > 0 {
			time.Sleep(d)
		}
		_, _ = unix.Write(l.fd, p.b)
	}
}

func ms(f float64) time.Duration { return time.Duration(f * float64(time.Millisecond)) }

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// openTun makes the namespace's network interface and returns its packets' file descriptor.
func openTun(ns, addr string) (int, error) {
	type result struct {
		fd  int
		err error
	}
	got := make(chan result)
	go func() {
		runtime.LockOSThread() // and never unlocked: the thread ends with this goroutine instead of going back to the pool in another namespace
		fd, err := func() (int, error) {
			nsfd, err := unix.Open("/run/netns/"+ns, unix.O_RDONLY|unix.O_CLOEXEC, 0)
			if err != nil {
				return 0, err
			}
			defer unix.Close(nsfd)
			if err := unix.Setns(nsfd, unix.CLONE_NEWNET); err != nil {
				return 0, err
			}
			fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
			if err != nil {
				return 0, err
			}
			ifr, err := unix.NewIfreq("bad0")
			if err != nil {
				return 0, err
			}
			ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
			return fd, unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr)
		}()
		got <- result{fd, err}
	}()
	r := <-got
	if r.err != nil {
		return 0, r.err
	}
	for _, a := range [][]string{{"addr", "add", addr + "/24", "dev", "bad0"}, {"link", "set", "bad0", "up", "txqueuelen", "1000"}, {"link", "set", "lo", "up"}} {
		if out, err := exec.Command("ip", append([]string{"-n", ns}, a...)...).CombinedOutput(); err != nil {
			return 0, fmt.Errorf("ip %s: %s", strings.Join(a, " "), out)
		}
	}
	return r.fd, nil
}

func main() {
	log.SetFlags(0)
	fds, addrs := map[string]int{}, map[string][4]byte{}
	for _, arg := range os.Args[1:] {
		ns, addr, _ := strings.Cut(arg, "=")
		var ip [4]byte
		if _, err := fmt.Sscanf(addr, "%d.%d.%d.%d", &ip[0], &ip[1], &ip[2], &ip[3]); err != nil {
			log.Fatalf("badnet: %q is not name=address", arg)
		}
		fd, err := openTun(ns, addr)
		if err != nil {
			log.Fatalf("badnet: %s: %v", ns, err)
		}
		fds[ns], addrs[ns] = fd, ip
	}
	links := map[[2]string]*link{}
	for a := range fds {
		to := map[[4]byte]*link{}
		for b, fd := range fds {
			if a != b {
				l := &link{fd: fd, out: make(chan packet, 1<<16)}
				links[[2]string{a, b}], to[addrs[b]] = l, l
				go l.run()
			}
		}
		go func(fd int) {
			buf := make([]byte, 1<<16)
			for {
				n, err := unix.Read(fd, buf)
				if err == unix.EINTR {
					continue
				}
				if err != nil {
					log.Fatalf("badnet: %s: %v", a, err)
				}
				if n >= 20 && buf[0]>>4 == 4 {
					if l := to[[4]byte(buf[16:20])]; l != nil {
						l.carry(buf[:n])
					}
				}
			}
		}(fds[a])
	}
	fmt.Println("ready")
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var q quality
		if err := json.Unmarshal(in.Bytes(), &q); err != nil {
			fmt.Println("error:", err)
			continue
		}
		if q.QueueMs == 0 {
			q.QueueMs = 200
		}
		is := func(want, name string) bool { return want == "*" || want == name }
		n := 0
		for k, l := range links {
			if is(q.A, k[0]) && is(q.B, k[1]) || is(q.A, k[1]) && is(q.B, k[0]) {
				l.mu.Lock()
				l.q = q
				l.mu.Unlock()
				n++
			}
		}
		if n == 0 {
			fmt.Println("error: no such link")
			continue
		}
		fmt.Println("ok")
	}
}
