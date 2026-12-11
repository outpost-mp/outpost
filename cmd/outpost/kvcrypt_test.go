package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"testing"
)

func kvTestKey(b byte) []byte { return bytes.Repeat([]byte{b}, kvKeyLen) }

func TestKVSealRoundTrip(t *testing.T) {
	h := kvHeader{Model: "m", Sig: "s", Tokens: 42, Created: 7}
	for _, size := range []int{0, 1, kvPiece - 1, kvPiece, kvPiece + 1, 3*kvPiece + 5} {
		plain := make([]byte, size)
		rand.Read(plain)
		var sealed, back bytes.Buffer
		if err := kvSeal(&sealed, bytes.NewReader(plain), kvTestKey(1), h); err != nil {
			t.Fatalf("%d: seal: %v", size, err)
		}
		if size > 64 && bytes.Contains(sealed.Bytes(), plain[:64]) {
			t.Fatalf("%d: the file holds plain cache bytes", size)
		}
		got, err := kvOpen(&back, bytes.NewReader(sealed.Bytes()), kvTestKey(1))
		if err != nil || got != h || !bytes.Equal(back.Bytes(), plain) {
			t.Fatalf("%d: open: %v header %+v same=%v", size, err, got, bytes.Equal(back.Bytes(), plain))
		}
		if _, err := kvOpen(&bytes.Buffer{}, bytes.NewReader(sealed.Bytes()), kvTestKey(2)); err == nil {
			t.Fatalf("%d: another chat's key opened the file", size)
		}
	}
}

// Two files sealed with the same chat key must not share a derived key (the
// pieces use a counter as nonce), and sealing never accepts a short key.
func TestKVSealFreshKeyPerFile(t *testing.T) {
	plain := bytes.Repeat([]byte("same cache "), 100)
	var a, b bytes.Buffer
	kvSeal(&a, bytes.NewReader(plain), kvTestKey(1), kvHeader{})
	kvSeal(&b, bytes.NewReader(plain), kvTestKey(1), kvHeader{})
	if bytes.Equal(a.Bytes()[len(a.Bytes())-64:], b.Bytes()[len(b.Bytes())-64:]) {
		t.Fatal("two files of the same cache are sealed identically")
	}
	if err := kvSeal(&bytes.Buffer{}, bytes.NewReader(plain), []byte("short"), kvHeader{}); err == nil {
		t.Fatal("a short key was accepted")
	}
}

func TestKVOpenRejectsChangedFiles(t *testing.T) {
	plain := make([]byte, 2*kvPiece+100)
	rand.Read(plain)
	var buf bytes.Buffer
	if err := kvSeal(&buf, bytes.NewReader(plain), kvTestKey(1), kvHeader{Model: "m", Sig: "s"}); err != nil {
		t.Fatal(err)
	}
	sealed := buf.Bytes()
	head := len(kvMagic) + 32
	hl := int(binary.BigEndian.Uint32(sealed[head:]))
	first := head + 4 + hl
	pl := int(binary.BigEndian.Uint32(sealed[first:]))
	piece := func(i int) []byte { o := first + i*(4+pl); return sealed[o : o+4+pl] }
	open := func(b []byte) error {
		_, err := kvOpen(&bytes.Buffer{}, bytes.NewReader(b), kvTestKey(1))
		return err
	}
	if open(sealed) != nil {
		t.Fatal("the untouched file must open")
	}
	cases := map[string][]byte{
		"cut after the first piece":  sealed[:first+4+pl],
		"cut after the second piece": sealed[:first+2*(4+pl)],
		"cut mid piece":              sealed[:len(sealed)-10],
		"empty":                      nil,
		"header only":                sealed[:first],
	}
	swapped := append([]byte(nil), sealed[:first]...)
	swapped = append(append(append(swapped, piece(1)...), piece(0)...), sealed[first+2*(4+pl):]...)
	cases["pieces swapped"] = swapped
	flipped := append([]byte(nil), sealed...)
	flipped[first+10] ^= 1
	cases["a bit flipped"] = flipped
	header := append([]byte(nil), sealed...)
	header[head+4+hl-3] ^= 1 // inside the header JSON
	cases["header changed"] = header
	for name, b := range cases {
		if open(b) == nil {
			t.Errorf("%s: the file opened", name)
		}
	}
}
