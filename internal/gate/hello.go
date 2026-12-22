package gate

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

// Reading the greeting (ClientHello) of a TLS connection, RFC 8446 section 4.1.2. The bytes are passed on
// unchanged; only the site name is compared. Anything unusual is refused rather than guessed at, because
// a server that reads it in another way than this code would be told another name.

const (
	maxHello    = 16 << 10
	maxRecord   = 16 << 10
	maxRecords  = 16
	recChange   = 0x14
	recShake    = 0x16
	extName     = 0
	extECH      = 0xfe0d // encrypted ClientHello: the real name is hidden in it
	extECHOuter = 0xfd00
	extESNI     = 0xffce // its draft forerunner
)

var errHello = errors.New("not an acceptable TLS greeting")

// readRecord reads one TLS record, header included.
func readRecord(r io.Reader) ([]byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(h[3:]))
	if h[1] != 3 || h[2] < 1 || h[2] > 3 || n == 0 || n > maxRecord {
		return nil, errHello
	}
	b := make([]byte, 5+n)
	copy(b, h[:])
	_, err := io.ReadFull(r, b[5:])
	return b, err
}

// checkHello reads a whole ClientHello from r, which may be split over records and packets, and returns
// the bytes read when it names the exit's site. afterRetry allows the empty change-cipher record that
// clients put before their second hello.
func (g *Gate) checkHello(e Exit, r io.Reader, afterRetry bool) ([]byte, error) {
	var raw, msg []byte
	for n := 0; n < maxRecords; n++ {
		rec, err := readRecord(r)
		if err != nil {
			return nil, err
		}
		if afterRetry && n == 0 && rec[0] == recChange && len(rec) == 6 && rec[5] == 1 {
			raw = append(raw, rec...)
			continue
		}
		if rec[0] != recShake {
			return nil, errHello
		}
		raw, msg = append(raw, rec...), append(msg, rec[5:]...)
		if len(msg) < 4 {
			continue
		}
		size := int(msg[1])<<16 | int(msg[2])<<8 | int(msg[3])
		if msg[0] != 1 || size > maxHello {
			return nil, errHello
		}
		if len(msg) < 4+size {
			continue
		}
		if len(msg) > 4+size { // a second message in the same record
			return nil, errHello
		}
		name, err := helloName(msg[4:])
		if err != nil {
			return nil, err
		}
		if e.Name == "" {
			// A listed address: TLS sends no name for one.
			if name != "" {
				g.block(name)
				return nil, errHello
			}
			return raw, nil
		}
		if !strings.EqualFold(name, e.Name) {
			g.block(name)
			return nil, errHello
		}
		return raw, nil
	}
	return nil, errHello
}

// helloName takes the site name out of a ClientHello body; "" when it has none.
func helloName(b []byte) (string, error) {
	bad := false
	take := func(n int) []byte {
		if n > len(b) {
			bad, b = true, nil
			return make([]byte, min(n, 2)) // enough for the length bytes below
		}
		v := b[:n]
		b = b[n:]
		return v
	}
	take(2 + 32)                                    // version, random
	take(int(take(1)[0]))                           // session id
	take(int(binary.BigEndian.Uint16(take(2)[:2]))) // cipher suites
	take(int(take(1)[0]))                           // compression methods
	total := int(binary.BigEndian.Uint16(take(2)))
	if bad || total != len(b) {
		return "", errHello
	}
	seen := map[uint16]bool{}
	name := ""
	for len(b) > 0 {
		kind := binary.BigEndian.Uint16(take(2))
		data := take(int(binary.BigEndian.Uint16(take(2))))
		if bad || seen[kind] || kind == extECH || kind == extECHOuter || kind == extESNI {
			return "", errHello
		}
		seen[kind] = true
		if kind != extName {
			continue
		}
		// One entry, of type host_name.
		if len(data) < 6 || int(binary.BigEndian.Uint16(data)) != len(data)-2 || data[2] != 0 ||
			int(binary.BigEndian.Uint16(data[3:])) != len(data)-5 {
			return "", errHello
		}
		name = string(data[5:])
		if strings.Trim(strings.ToLower(name), "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" || strings.HasSuffix(name, ".") {
			return "", errHello
		}
	}
	return name, nil
}

// retryRandom marks a ServerHello that asks the client for a second hello (HelloRetryRequest).
var retryRandom = []byte{
	0xCF, 0x21, 0xAD, 0x74, 0xE5, 0x9A, 0x61, 0x11, 0xBE, 0x1D, 0x8C, 0x02, 0x1E, 0x65, 0xB8, 0x91,
	0xC2, 0xA2, 0x11, 0x16, 0x7A, 0xBB, 0x8C, 0x5E, 0x07, 0x9E, 0x09, 0xE2, 0xC8, 0xA8, 0x33, 0x9C,
}

// checkRetry passes on the server's first record. When that asks for a second hello, the second one is
// checked like the first before it leaves. Nothing else from the program is sent until then.
func (g *Gate) checkRetry(e Exit, c, up net.Conn) error {
	_ = up.SetReadDeadline(time.Now().Add(helloTime))
	rec, err := readRecord(up)
	if err != nil {
		return err
	}
	_ = up.SetReadDeadline(time.Time{})
	if _, err := c.Write(rec); err != nil {
		return err
	}
	if rec[0] != recShake || len(rec) < 5+4+2+32 || rec[5] != 2 || !bytes.Equal(rec[11:43], retryRandom) {
		return nil
	}
	_ = c.SetReadDeadline(time.Now().Add(helloTime))
	second, err := g.checkHello(e, c, true)
	if err != nil {
		return err
	}
	_ = c.SetReadDeadline(time.Time{})
	_, err = up.Write(second)
	return err
}
