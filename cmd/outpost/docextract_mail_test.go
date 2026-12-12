package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestEmlText(t *testing.T) {
	mail := strings.Join([]string{
		"From: =?UTF-8?Q?Ren=C3=A9e_Lamb?= <renee@example.local>",
		"To: Team <team@example.local>",
		"Cc: Ops <ops@example.local>",
		"Date: Tue, 01 Dec 2026 09:30:00 +0100",
		"Subject: =?UTF-8?B?UXVhcnRlcmx5IHBsYW4g4oCTIGRyYWZ0?=",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="outer"`,
		"",
		"--outer",
		`Content-Type: multipart/alternative; boundary="alt"`,
		"",
		"--alt",
		"Content-Type: text/plain; charset=utf-8",
		"Content-Transfer-Encoding: quoted-printable",
		"",
		"The budget for the caf=C3=A9 is 4 200 euros, signed off by Ren=C3=A9e. This is a long line that=",
		" goes on.",
		"--alt",
		"Content-Type: text/html; charset=utf-8",
		"",
		"<p>HTML copy that should not be used</p>",
		"--alt--",
		"--outer",
		`Content-Type: application/pdf; name="plan.pdf"`,
		"Content-Disposition: attachment; filename=\"plan.pdf\"",
		"Content-Transfer-Encoding: base64",
		"",
		"JVBERi0xLjQK",
		"--outer",
		"Content-Type: message/rfc822",
		"",
		"From: old@example.local",
		"Subject: Earlier note",
		"Content-Type: text/html; charset=iso-8859-1",
		"Content-Transfer-Encoding: base64",
		"",
		"PHA+VGhlIGRlYWRsaW5lIGlzIEZyaWRheSDgIG5vb24uPC9wPg==",
		"--outer--",
		"",
	}, "\r\n")
	text, info, err := extractDocument("plan.eml", []byte(mail))
	if err != nil || info.Kind != "eml" {
		t.Fatalf("%v %+v", err, info)
	}
	for _, want := range []string{"From: Renée Lamb <renee@example.local>", "To: Team <team@example.local>", "Cc: Ops", "Date: 2026-12-01 09:30 +0100",
		"Subject: Quarterly plan – draft", "Attachments (not read): plan.pdf", "café is 4 200 euros, signed off by Renée. This is a long line that goes on.",
		"[forwarded message]", "Subject: Earlier note", "The deadline is Friday à noon."} {
		if !strings.Contains(text, want) {
			t.Fatalf("lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "HTML copy") || strings.Contains(text, "JVBER") {
		t.Fatalf("read the wrong alternative or the attachment:\n%s", text)
	}
	// A file named .eml that is not an email is still read as the text it is, as before.
	if text, _, err := extractDocument("notes.eml", []byte("just some notes\nwith two lines\n")); err != nil || !strings.Contains(text, "two lines") {
		t.Fatalf("plain .eml: %q %v", text, err)
	}
	// Deep nesting stops, it does not recurse forever.
	deep := "Subject: x\r\nContent-Type: message/rfc822\r\n\r\n"
	for range 50 {
		deep += "Subject: x\r\nContent-Type: message/rfc822\r\n\r\n"
	}
	if _, _, err := extractDocument("deep.eml", []byte(deep+"end\r\n")); err != nil {
		t.Fatal(err)
	}
}

// cfbNode is a stream (data) or a storage (kids) for buildCFB.
type cfbNode struct {
	name string
	data []byte
	kids []*cfbNode
	dir  bool
}

// buildCFB writes a version 3 compound file the way Outlook does: streams under 4096 bytes in the mini stream,
// each storage's children in a balanced sibling tree sorted by name length, then upper-case name.
func buildCFB(kids []*cfbNode) []byte {
	le := binary.LittleEndian
	type ent struct {
		n                  *cfbNode
		typ                byte
		left, right, child uint32
		start              uint32
		size               uint64
	}
	ents := []*ent{{n: &cfbNode{name: "Root Entry"}, typ: 5, left: oleFreeSect, right: oleFreeSect, child: oleFreeSect}}
	var mini, big []byte
	var miniFAT []uint32
	type bigRef struct {
		e   *ent
		off int
	}
	var bigs []bigRef
	var add func(kids []*cfbNode) uint32
	add = func(kids []*cfbNode) uint32 {
		sort.Slice(kids, func(i, j int) bool {
			a, b := utf16.Encode([]rune(kids[i].name)), utf16.Encode([]rune(kids[j].name))
			if len(a) != len(b) {
				return len(a) < len(b)
			}
			return strings.ToUpper(kids[i].name) < strings.ToUpper(kids[j].name)
		})
		idx := make([]uint32, len(kids))
		for i, k := range kids {
			e := &ent{n: k, typ: 2, left: oleFreeSect, right: oleFreeSect, child: oleFreeSect, start: oleEndOfChain}
			if k.dir {
				e.typ = 1
			}
			ents = append(ents, e)
			idx[i] = uint32(len(ents) - 1)
		}
		for i, k := range kids {
			e := ents[idx[i]]
			if k.dir {
				e.child = add(k.kids)
			} else if len(k.data) > 0 {
				e.size = uint64(len(k.data))
				if len(k.data) < 4096 {
					e.start = uint32(len(mini) / 64)
					n := (len(k.data) + 63) / 64
					for j := 0; j < n; j++ {
						if j == n-1 {
							miniFAT = append(miniFAT, oleEndOfChain)
						} else {
							miniFAT = append(miniFAT, uint32(len(mini)/64+j+1))
						}
					}
					pad := make([]byte, n*64)
					copy(pad, k.data)
					mini = append(mini, pad...)
				} else {
					bigs = append(bigs, bigRef{e, len(big)})
					pad := make([]byte, (len(k.data)+511)/512*512)
					copy(pad, k.data)
					big = append(big, pad...)
				}
			}
		}
		var tree func(lo, hi int) uint32
		tree = func(lo, hi int) uint32 {
			if lo >= hi {
				return oleFreeSect
			}
			mid := (lo + hi) / 2
			e := ents[idx[mid]]
			e.left, e.right = tree(lo, mid), tree(mid+1, hi)
			return idx[mid]
		}
		return tree(0, len(kids))
	}
	ents[0].child = add(kids)
	for len(ents)%4 != 0 {
		ents = append(ents, &ent{n: &cfbNode{}, typ: 0, left: oleFreeSect, right: oleFreeSect, child: oleFreeSect})
	}
	nDir := len(ents) / 4
	mfBytes := make([]byte, (len(miniFAT)*4+511)/512*512)
	for i := range len(mfBytes) / 4 {
		v := uint32(oleFreeSect)
		if i < len(miniFAT) {
			v = miniFAT[i]
		}
		le.PutUint32(mfBytes[4*i:], v)
	}
	nMF := len(mfBytes) / 512
	miniPad := make([]byte, (len(mini)+511)/512*512)
	copy(miniPad, mini)
	nMini := len(miniPad) / 512
	nBig := len(big) / 512
	nfat := 1
	for (nfat+nDir+nMF+nMini+nBig+127)/128 > nfat {
		nfat++
	}
	fat := make([]uint32, nfat*128)
	for i := range fat {
		fat[i] = oleFreeSect
	}
	for i := 0; i < nfat; i++ {
		fat[i] = 0xFFFFFFFD
	}
	run := func(start, n int) {
		for i := 0; i < n; i++ {
			if i == n-1 {
				fat[start+i] = oleEndOfChain
			} else {
				fat[start+i] = uint32(start + i + 1)
			}
		}
	}
	dirStart, mfStart, miniStart, bigStart := nfat, nfat+nDir, nfat+nDir+nMF, nfat+nDir+nMF+nMini
	run(dirStart, nDir)
	run(mfStart, nMF)
	run(miniStart, nMini)
	for _, b := range bigs {
		n := (int(b.e.size) + 511) / 512
		b.e.start = uint32(bigStart + b.off/512)
		run(int(b.e.start), n)
	}
	ents[0].size = uint64(len(mini))
	ents[0].start = oleEndOfChain
	if nMini > 0 {
		ents[0].start = uint32(miniStart)
	}
	h := make([]byte, 512)
	copy(h, oleMagic)
	le.PutUint16(h[0x18:], 0x3E)
	le.PutUint16(h[0x1A:], 3)
	le.PutUint16(h[0x1C:], 0xFFFE)
	le.PutUint16(h[0x1E:], 9)
	le.PutUint16(h[0x20:], 6)
	le.PutUint32(h[0x2C:], uint32(nfat))
	le.PutUint32(h[0x30:], uint32(dirStart))
	le.PutUint32(h[0x38:], 4096)
	if nMF > 0 {
		le.PutUint32(h[0x3C:], uint32(mfStart))
	} else {
		le.PutUint32(h[0x3C:], oleEndOfChain)
	}
	le.PutUint32(h[0x40:], uint32(nMF))
	le.PutUint32(h[0x44:], oleEndOfChain)
	for i := 0; i < 109; i++ {
		v := uint32(oleFreeSect)
		if i < nfat {
			v = uint32(i)
		}
		le.PutUint32(h[0x4C+4*i:], v)
	}
	out := h
	for _, v := range fat {
		out = le.AppendUint32(out, v)
	}
	for _, e := range ents {
		d := make([]byte, 128)
		if e.typ != 0 {
			u := utf16.Encode([]rune(e.n.name))
			for i, c := range u {
				le.PutUint16(d[2*i:], c)
			}
			le.PutUint16(d[64:], uint16(2*len(u)+2))
		}
		d[66], d[67] = e.typ, 1
		le.PutUint32(d[68:], e.left)
		le.PutUint32(d[72:], e.right)
		le.PutUint32(d[76:], e.child)
		le.PutUint32(d[116:], e.start)
		le.PutUint64(d[120:], e.size)
		out = append(out, d...)
	}
	out = append(out, mfBytes...)
	out = append(out, miniPad...)
	return append(out, big...)
}

func u16(s string) []byte {
	var b []byte
	for _, c := range utf16.Encode([]rune(s)) {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return b
}

func msgStream(id string, s string) *cfbNode {
	return &cfbNode{name: "__substg1.0_" + id + "001F", data: u16(s)}
}

// testMsg builds an Outlook message: sender, recipients, subject, a sent time, a body and two attachments.
func testMsg(body string, sent time.Time) []byte {
	props := make([]byte, 32)
	ft := uint64(sent.Unix()+11644473600) * 10_000_000
	e := make([]byte, 16)
	binary.LittleEndian.PutUint32(e, 0x0039<<16|0x0040)
	binary.LittleEndian.PutUint64(e[8:], ft)
	props = append(props, e...)
	att := func(n int, name string, data []byte) *cfbNode {
		return &cfbNode{name: "__attach_version1.0_#0000000" + string(rune('0'+n)), dir: true, kids: []*cfbNode{
			msgStream("3707", name), {name: "__substg1.0_37010102", data: data}, {name: "__properties_version1.0", data: make([]byte, 8)}}}
	}
	recip := &cfbNode{name: "__recip_version1.0_#00000000", dir: true, kids: []*cfbNode{msgStream("3001", "Ola Nordmann"), msgStream("39FE", "ola@example.local")}}
	kids := []*cfbNode{
		{name: "__properties_version1.0", data: props},
		msgStream("0037", "Shipment for Tromsø"),
		msgStream("0C1A", "Ingrid Vale"),
		msgStream("5D01", "ingrid@example.local"),
		msgStream("0C1F", "/O=EXAMPLE/OU=FIRST/CN=RECIPIENTS/CN=INGRID"),
		msgStream("0E04", "Ola Nordmann"),
		msgStream("0E03", "Kari Holm"),
		recip,
		att(0, "manifest.xlsx", []byte("PK")),
		att(1, "photo.jpg", make([]byte, 5000)),
	}
	if body != "" {
		kids = append(kids, msgStream("1000", body))
	} else {
		kids = append(kids, &cfbNode{name: "__substg1.0_10130102", data: []byte("<html><body><p>Pallets: <b>14</b></p><p>Gate 3</p></body></html>")})
	}
	return buildCFB(kids)
}

func TestMsgText(t *testing.T) {
	sent := time.Date(2026, 11, 30, 14, 5, 0, 0, time.UTC)
	long := strings.Repeat("Padding line so the body is a big stream. ", 200) + "The shipment leaves on 3 December with 14 pallets."
	text, info, err := extractDocument("ship.msg", testMsg(long, sent))
	if err != nil || info.Kind != "msg" {
		t.Fatalf("%v %+v", err, info)
	}
	for _, want := range []string{"From: Ingrid Vale <ingrid@example.local>", "To: Ola Nordmann", "Cc: Kari Holm", "Date: 2026-11-30 14:05 UTC",
		"Subject: Shipment for Tromsø", "Attachments (not read): manifest.xlsx, photo.jpg", "leaves on 3 December with 14 pallets."} {
		if !strings.Contains(text, want) {
			t.Fatalf("lacks %q:\n%.600s", want, text)
		}
	}
	if strings.Contains(text, "/O=EXAMPLE") {
		t.Fatal("the Exchange path was shown as the address")
	}
	text, _, err = extractDocument("ship.msg", testMsg("", sent))
	if err != nil || !strings.Contains(text, "Pallets: 14") || !strings.Contains(text, "Gate 3") {
		t.Fatalf("HTML body: %v\n%s", err, text)
	}
	// Not a compound file, a compound file that is not a message, a cut file.
	for name, data := range map[string][]byte{
		"text.msg":  []byte("hello"),
		"doc.msg":   buildCFB([]*cfbNode{{name: "WordDocument", data: make([]byte, 600)}}),
		"short.msg": testMsg("x", sent)[:1500],
	} {
		if _, _, err := extractDocument(name, data); err == nil {
			t.Fatalf("%s read", name)
		}
	}
}

// Real Outlook messages from a test folder given by OUTPOST_MSG_SAMPLES (not in the repo): each must read without error.
func TestMsgSamples(t *testing.T) {
	dir := os.Getenv("OUTPOST_MSG_SAMPLES")
	if dir == "" {
		t.Skip("OUTPOST_MSG_SAMPLES not set")
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		data, err := os.ReadFile(dir + "/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		text, _, err := extractDocumentMax(f.Name(), data, 64<<20, maxDocText)
		if err != nil {
			t.Fatalf("%s: %v", f.Name(), err)
		}
		t.Logf("%s:\n%.700s", f.Name(), text)
	}
}

func FuzzMsg(f *testing.F) {
	f.Add(testMsg("hello", time.Unix(1_800_000_000, 0)))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = extractDocument("f.msg", data)
	})
}

// testdata/mail-ship.msg.gz is the message the lab's live.read-email check sends (built by testMsg).
func TestMsgFixture(t *testing.T) {
	text, _, err := extractDocument("ship.msg", gunzipTestdata(t, "testdata/mail-ship.msg.gz"))
	if err != nil || !strings.Contains(text, "loading gate 7") || !strings.Contains(text, "Bjørn Kvale") || !strings.Contains(text, "Subject: Shipment for Tromsø") {
		t.Fatalf("%v\n%s", err, text)
	}
}

func gunzipTestdata(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMboxText(t *testing.T) {
	box := "From alice@example.local Mon Dec  1 09:00:00 2026\n" +
		"From: Alice <alice@example.local>\nSubject: Lunch\nDate: Mon, 01 Dec 2026 09:00:00 +0000\n\nLunch is at the canteen at noon.\n" +
		">From the menu: soup.\n\n" +
		"From bob@example.local Mon Dec  1 10:00:00 2026\n" +
		"From: Bob <bob@example.local>\nSubject: =?UTF-8?Q?Caf=C3=A9_order?=\nContent-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: base64\n\n" +
		"VGhlIGNvZmZlZSBvcmRlciBpcyAxOCBjdXBzLg==\n\n" +
		"From broken@example.local Mon Dec  1 11:00:00 2026\nnot an email at all\n"
	text, info, err := extractDocument("inbox.mbox", []byte(box))
	if err != nil || info.Kind != "mbox" || info.Pages != 3 {
		t.Fatalf("%v %+v\n%s", err, info, text)
	}
	for _, want := range []string{"[message 1]", "Subject: Lunch", "canteen at noon", "From the menu: soup", "[message 2]", "Subject: Café order",
		"18 cups", "[message 3]", "could not be read"} {
		if !strings.Contains(text, want) {
			t.Fatalf("lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(docBlock(info, text), "a mailbox of 3 messages") {
		t.Fatal(docBlock(info, text))
	}
	if _, _, err := extractDocument("x.mbox", []byte("hello")); err == nil {
		t.Fatal("not a mailbox was read")
	}
	// Many messages stop at the cap.
	many := strings.Repeat("From a@example.local Mon Dec  1 09:00:00 2026\nSubject: hi\n\nbody\n\n", maxMboxMessages+50)
	if text, info, err := extractDocument("many.mbox", []byte(many)); err != nil || info.Pages != maxMboxMessages+50 || !strings.Contains(text, "50 more messages not read") {
		t.Fatalf("%v %d %.200q", err, info.Pages, text[len(text)-200:])
	}
}
