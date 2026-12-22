package gate

import (
	"encoding/binary"
	"net"
	"net/netip"
	"strings"
)

// ServeNames answers name lookups inside a sealed space: a listed name gets its listener's address, every
// other name "no such name" at once, so a program fails fast and the admin can see what it wanted. No
// question ever leaves the machine.
func (g *Gate) ServeNames(pc net.PacketConn, addrs map[string]netip.Addr) {
	if !g.track(pc) {
		return
	}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer g.untrack(pc)
		buf := make([]byte, 513)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			g.mu.Lock()
			g.tick()
			g.queries++
			drop := g.queries > maxQueries
			g.mu.Unlock()
			if drop || n > 512 {
				continue
			}
			if reply := g.answer(buf[:n], addrs); reply != nil {
				_, _ = pc.WriteTo(reply, from)
			}
		}
	}()
}

// answer makes the reply to one DNS query (RFC 1035 section 4), nil when it is not a plain question.
func (g *Gate) answer(q []byte, addrs map[string]netip.Addr) []byte {
	const typeA, typeAAAA, classIN = 1, 28, 1
	if len(q) < 12 || q[2]&0xF8 != 0 || binary.BigEndian.Uint16(q[4:]) != 1 || binary.BigEndian.Uint32(q[6:]) != 0 {
		return nil // a reply, another operation, or not exactly one question
	}
	var labels []string
	i, total := 12, 0
	for {
		if i >= len(q) {
			return nil
		}
		n := int(q[i])
		i++
		if n == 0 {
			break
		}
		if total += n + 1; n > 63 || i+n > len(q) || total > 254 {
			return nil // also refuses compression, which a question has no use for
		}
		labels = append(labels, string(q[i:i+n]))
		i += n
	}
	if i+4 > len(q) {
		return nil
	}
	kind, class := binary.BigEndian.Uint16(q[i:]), binary.BigEndian.Uint16(q[i+2:])
	end := i + 4
	name := strings.ToLower(strings.Join(labels, "."))
	addr, ok := addrs[name]

	r := append([]byte(nil), q[:end]...)
	r[2] = 0x84 | q[2]&1 // reply, authoritative, recursion desired copied
	r[3] = 0x80          // recursion available: some resolvers ignore a server without it
	copy(r[6:12], make([]byte, 6))
	switch {
	case !ok:
		r[3] |= 3 // no such name
		g.block(name)
	case kind == typeA && class == classIN:
		r[7] = 1
		r = append(r, 0xC0, 12, 0, typeA, 0, classIN, 0, 0, 0, 60, 0, 4)
		a4 := addr.As4()
		r = append(r, a4[:]...)
	} // any other type of a listed name, AAAA included: it exists and has none
	return r
}
