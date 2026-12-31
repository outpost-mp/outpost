package main

// Wake-on-LAN (idea 29): nodes report their network cards' MAC addresses in
// the hello, and the controller can send a magic packet to a node that is
// offline: from its card (Wake) or, with the setting on, when a task is
// waiting for a worker. Needs Wake-on-LAN turned on in the machine's firmware
// and OS, and the controller on the same network segment (broadcasts do not
// cross routers).

import (
	"errors"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"
)

// wakeMACs lists this machine's MAC addresses for interfaces that are up,
// not loopback, and have an IPv4 address (the ones Wake-on-LAN can use).
func wakeMACs() []string {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || len(ifc.HardwareAddr) != 6 {
			continue
		}
		addrs, _ := ifc.Addrs()
		v4 := false
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				v4 = true
			}
		}
		if v4 {
			out = append(out, ifc.HardwareAddr.String())
		}
	}
	sort.Strings(out)
	return out
}

// magicPacket is 6 bytes of 0xFF and the MAC 16 times.
func magicPacket(mac string) ([]byte, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return nil, errors.New("not a MAC address: " + mac)
	}
	p := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		p = append(p, 0xFF)
	}
	for i := 0; i < 16; i++ {
		p = append(p, hw...)
	}
	return p, nil
}

// wakeTargets are where the packet goes: the limited broadcast, and the /24
// broadcast of the address the node last connected from (helps when the
// controller has several networks).
func wakeTargets(lastAddr string) []string {
	out := []string{"255.255.255.255:9"}
	host, _, err := net.SplitHostPort(lastAddr)
	if err != nil {
		host = lastAddr
	}
	if ip := net.ParseIP(host).To4(); ip != nil && !ip.IsLoopback() {
		out = append(out, net.IPv4(ip[0], ip[1], ip[2], 255).String()+":9")
	}
	return out
}

// sendWake is replaceable in tests.
var sendWake = func(target string, pkt []byte) error {
	conn, err := net.Dial("udp4", target)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write(pkt)
	return err
}

// wakeNode sends magic packets for every MAC the node reported.
func (c *Controller) wakeNode(id string) error { return c.wakeNodeAs(id, true) }

// wakeNodeAs is wakeNode. Without fresh, a node that did not wake before stays marked so until it connects: a task that
// waits all night tries it again and again, which is no news to tell and nothing for a chat to wait for.
func (c *Controller) wakeNodeAs(id string, fresh bool) error {
	c.mu.Lock()
	n := c.nodes[id]
	if n == nil {
		c.mu.Unlock()
		return errors.New(gone("node"))
	}
	var macs []string
	if n.Hello != nil {
		macs = n.Hello.MACs
	}
	addr := n.LastAddr
	online := c.peekLiveLocked(id).conn != nil
	c.mu.Unlock()
	if online {
		return errors.New("the node is already online, so there is nothing to wake")
	}
	if len(macs) == 0 {
		return errors.New("this node has not reported a network card yet: update it and let it connect once, then it can be woken")
	}
	var errs []string
	sent := 0
	for _, mac := range macs {
		pkt, err := magicPacket(mac)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		for _, t := range wakeTargets(addr) {
			if err := sendWake(t, pkt); err != nil {
				errs = append(errs, t+": "+err.Error())
				continue
			}
			sent++
		}
	}
	if sent == 0 {
		return errors.New("could not send the wake packet: " + strings.Join(errs, "; "))
	}
	c.mu.Lock()
	c.liveLocked(id).woken = time.Now()
	c.wakeTryLocked(id, time.Now(), fresh)
	c.mu.Unlock()
	return nil
}

const wakeEvery = 10 * time.Minute

// wakeForWork wakes offline nodes that could take work (inside their hours,
// carrying label if one is asked for, with a known MAC) when the setting is
// on, and nodes that sleep when idle (sleep.go) whatever the setting says. Each node is woken at most once per wakeEvery,
// so whatever waits calls this again and again: a node's hours may open, or a packet get lost. since is when it began to
// wait (zero: just now). A node that went to sleep after that without a model, or paused, was awake and of no use: waking
// it again would only switch the machine on and off all night.
func (c *Controller) wakeForWork(label string, since time.Time, named func(string) bool) {
	c.mu.Lock()
	now := time.Now()
	var ids, hand []string
	for id, n := range c.nodes {
		if !c.settings.WakeForWork && n.AsleepSince == nil { // a node Outpost put to sleep is woken whatever the setting says
			continue
		}
		if on := c.peekLiveLocked(id).conn != nil; on || n.Hello == nil || len(n.Hello.MACs) == 0 || !n.Hours.open(now) {
			continue
		}
		if label != "" && !hasLabel(n.Labels, label) {
			continue
		}
		if t := c.peekLiveLocked(id).woken; !t.IsZero() && now.Sub(t) < wakeEvery {
			continue
		}
		if hb := c.peekLiveLocked(id).hb; hb != nil && !since.IsZero() && n.AsleepSince != nil && n.AsleepSince.After(since) && (hb.Paused || hb.LoadedModel == "") {
			continue
		}
		if c.nodeByHandLocked(id) {
			hand = append(hand, id)
			continue
		}
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range hand { // Auto passes over its model: woken only for a task that a person gave the node
		if named != nil && named(id) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if err := c.wakeNodeAs(id, false); err != nil {
			log.Printf("waking node %s for a waiting task: %v", id, explainErr(err))
			c.mu.Lock()
			if c.nodes[id] != nil {
				c.liveLocked(id).woken = now // the next try in wakeEvery, as after a packet that went out
			}
			c.mu.Unlock()
			continue
		}
		log.Printf("sent a Wake-on-LAN packet to node %s: a task is waiting for a worker", id)
	}
}

func (c *Controller) handleWakeNode(w http.ResponseWriter, r *http.Request) {
	if err := c.wakeNode(r.PathValue("id")); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
