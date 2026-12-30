package main

// Saved emails: .eml (internet mail, RFC 5322 with MIME parts) and .msg (Outlook, a compound file read with
// docextract_ole.go). Both come out as a short header block (From, To, Cc, Date, Subject, Attachments) and the
// message text. Attachments are listed by name and not read.

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
)

const (
	maxMailParts = 200     // MIME parts walked in one email, nested ones included
	maxMailDepth = 6       // multipart and forwarded-message nesting
	maxMailPart  = 8 << 20 // decoded bytes kept from one part
)

// mailHead writes the header block shared by both readers.
func mailHead(b *strings.Builder, from, to, cc, date, subject string, attach []string) {
	for _, kv := range [][2]string{{"From", from}, {"To", to}, {"Cc", cc}, {"Date", date}, {"Subject", subject}} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			fmt.Fprintf(b, "%s: %s\n", kv[0], v)
		}
	}
	if len(attach) > 0 {
		fmt.Fprintf(b, "Attachments (not read): %s\n", strings.Join(attach, ", "))
	}
}

// ---- .eml ----

// mailCharset turns text in the named charset into UTF-8. A name that is not known, or none, leaves it to
// decodeText to work out; what is no text at all is cleaned of invalid bytes.
func mailCharset(charset string, b []byte) string {
	if text, _, ok := decodeText(b, charset); ok {
		return text
	}
	return strings.ToValidUTF8(string(b), "")
}

var mailWords = &mime.WordDecoder{CharsetReader: func(charset string, in io.Reader) (io.Reader, error) {
	b, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil {
		return nil, err
	}
	return strings.NewReader(mailCharset(charset, b)), nil
}}

func mailHeader(h mail.Header, key string) string {
	v := h.Get(key)
	if d, err := mailWords.DecodeHeader(v); err == nil {
		v = d
	}
	return strings.Join(strings.Fields(v), " ")
}

// mailWalk collects the text of one email's parts in their order (an alternative keeps its plain text, or
// its HTML when that is all it has), and the names of attachments.
type mailWalk struct {
	texts    []mailText
	attach   []string
	parts    int
	forwards []string
	quiet    bool // the message's text is known already: only attachments and forwarded messages are still taken
}

type mailText struct {
	text string
	kind string // text/plain, text/html or another text type
}

func (w *mailWalk) add(text, kind string) {
	if strings.TrimSpace(text) != "" { // some programs send an empty plain part beside the HTML
		w.texts = append(w.texts, mailText{text, kind})
	}
}

// mailMediaType is mime.ParseMediaType for headers as programs really write them: when one parameter is malformed, as in
// name=my page.html without quotes, it still gives the type and the other parameters, and that one as it stands.
func mailMediaType(v string) (string, map[string]string) {
	kind, params, err := mime.ParseMediaType(v)
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) {
		return "", nil
	}
	if err == nil {
		return kind, params
	}
	params = map[string]string{}
	// Each one is read behind a short type: behind the header's own, a long type with many of them took minutes.
	for _, one := range strings.Split(v, ";")[1:] {
		if _, p, err := mime.ParseMediaType("a/b;" + one); err == nil {
			for k, val := range p {
				params[k] = val
			}
		} else if k, val, ok := strings.Cut(one, "="); ok {
			params[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(val, "\" \t\r\n")
		}
	}
	return kind, params
}

func (w *mailWalk) part(header map[string][]string, body io.Reader, depth int) {
	w.parts++
	if w.parts > maxMailParts || depth > maxMailDepth {
		return
	}
	get := func(k string) string {
		if v := header[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	ctype, params := mailMediaType(get("Content-Type"))
	if ctype == "" || strings.HasPrefix(ctype, "multipart/") && params["boundary"] == "" { // no parts to be found: read it as it is
		ctype, params = "text/plain", nil
	}
	disp, dparams := mailMediaType(get("Content-Disposition"))
	name := dparams["filename"]
	if name == "" {
		name = params["name"]
	}
	if d, err := mailWords.DecodeHeader(name); err == nil {
		name = d
	}
	switch enc := strings.ToLower(strings.TrimSpace(get("Content-Transfer-Encoding"))); enc {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body) // skips the line breaks
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	if strings.HasPrefix(ctype, "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		alt := ctype == "multipart/alternative"
		before, quiet := len(w.texts), w.quiet
		for w.parts <= maxMailParts {
			p, err := mr.NextRawPart()
			if err != nil {
				break
			}
			w.part(p.Header, p, depth+1)
			if alt && !w.quiet && slices.ContainsFunc(w.texts[before:], func(t mailText) bool { return t.kind == "text/plain" }) { // an alternative's plain text is enough
				w.texts = append(w.texts[:before], slices.DeleteFunc(w.texts[before:], func(t mailText) bool { return t.kind == "text/html" })...)
				w.quiet = true // Apple Mail puts the attachments in the HTML alternative
			}
		}
		w.quiet = quiet
		return
	}
	// The first part is the message itself: a name on it does not make it an attachment.
	if disp == "attachment" || (name != "" && disp != "inline" && w.parts > 1) || !(strings.HasPrefix(ctype, "text/") || ctype == "message/rfc822") {
		if name == "" {
			name = "unnamed " + ctype
		}
		w.attach = append(w.attach, name)
		return
	}
	if w.quiet && ctype != "message/rfc822" {
		return
	}
	data, _ := io.ReadAll(io.LimitReader(body, maxMailPart))
	switch ctype {
	case "message/rfc822":
		if t, err := emlTextDepth(data, depth+1); err == nil {
			w.forwards = append(w.forwards, t)
		}
	case "text/html":
		w.add(htmlToText(mailCharset(params["charset"], data)), ctype)
	default:
		w.add(mailCharset(params["charset"], data), ctype)
	}
}

func emlText(data []byte) (string, error) {
	t, err := emlTextDepth(data, 0)
	if err != nil && utf8.Valid(data) { // not a parseable email: read it as the plain text it was read as before
		return string(data), nil
	}
	return t, err
}

func emlTextDepth(data []byte, depth int) (string, error) {
	m, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("not an email: %w", err)
	}
	if m.Header.Get("From") == "" && m.Header.Get("Subject") == "" && m.Header.Get("Content-Type") == "" {
		return "", errors.New("not an email: no From, Subject or Content-Type header")
	}
	w := &mailWalk{}
	w.part(m.Header, m.Body, depth)
	var b strings.Builder
	date := mailHeader(m.Header, "Date")
	if d, err := m.Header.Date(); err == nil {
		date = d.Format("2006-01-02 15:04 -0700")
	}
	mailHead(&b, mailHeader(m.Header, "From"), mailHeader(m.Header, "To"), mailHeader(m.Header, "Cc"), date, mailHeader(m.Header, "Subject"), w.attach)
	var body []string
	for _, t := range w.texts {
		body = append(body, t.text)
	}
	b.WriteString("\n" + strings.TrimSpace(strings.ReplaceAll(strings.Join(body, "\n\n"), "\r\n", "\n")) + "\n")
	for _, f := range w.forwards {
		b.WriteString("\n[forwarded message]\n" + f)
	}
	return b.String(), nil
}

// ---- .msg (Outlook) ----

// msgProps finds the string properties of one message, recipient or attachment storage: "__substg1.0_IIIITTTT"
// streams, where IIII is the property id and TTTT its type (001F UTF-16, 001E 8-bit text, 0102 binary). It maps
// "IIIITTTT" to the stream's directory entry, which is read only when asked for.
type msgPropSet struct {
	f    *oleFile
	idx  map[string]int
	page encoding.Encoding // of the 8-bit texts
}

// msgPage is what the 8-bit texts of a message are encoded in: the code page it names, or that of its language.
func msgPage(f *oleFile, kids []int) encoding.Encoding {
	for _, c := range kids {
		if !strings.EqualFold(f.entries[c].name, "__properties_version1.0") {
			continue
		}
		s := f.streamAtMax(c, 1<<20)
		value := func(id uint32) uint16 {
			for off := 32; off+16 <= len(s); off += 16 {
				if binary.LittleEndian.Uint32(s[off:]) == id<<16|3 {
					return uint16(binary.LittleEndian.Uint32(s[off+8:]))
				}
			}
			return 0
		}
		for _, e := range []encoding.Encoding{biffPage(value(0x3FFD)), wordLanguage(value(0x3FF1)), biffPage(value(0x3FDE))} {
			if e != encNames["cp1252"] {
				return e
			}
		}
		break // a file can list one large stream many times
	}
	return encNames["cp1252"]
}

func msgProps(f *oleFile, kids []int, page encoding.Encoding) msgPropSet {
	p := msgPropSet{f, map[string]int{}, page}
	for _, c := range kids {
		e := f.entries[c]
		if e.typ == 2 && len(e.name) == 20 && strings.HasPrefix(strings.ToUpper(e.name), "__SUBSTG1.0_") {
			p.idx[strings.ToUpper(e.name[12:])] = c
		}
	}
	return p
}

// Limits on what one .msg property may give. A directory entry costs 128 bytes of the file and may name any
// stream, so hundreds of entries can all point at the one large stream: each property is read only up to the
// size its kind can use.
const (
	msgMaxName     = 1024           // bytes of one attachment name (512 characters; file names end at 255)
	msgMaxNames    = 32 << 10       // characters of attachment names listed from one message
	msgMaxHeader   = 64 << 10       // bytes of From, To, Cc or Subject
	msgMaxBody     = 8 * maxDocText // bytes of the plain text body: more than the text kept from one document
	msgMaxHTMLBody = maxMailPart    // bytes of the HTML body, as for one part of an .eml
)

// raw returns at most the first limit bytes of a property's stream.
func (p msgPropSet) raw(key string, limit int) ([]byte, bool) {
	i, ok := p.idx[key]
	if !ok {
		return nil, false
	}
	return p.f.streamAtMax(i, limit), true
}

// msgString returns a string property, read from at most the first limit bytes of its stream.
func msgString(p msgPropSet, id string, limit int) string {
	if b, ok := p.raw(id+"001F", limit&^1); ok {
		return strings.TrimRight(decodeUTF16LE(b), "\x00")
	}
	if b, ok := p.raw(id+"001E", limit); ok {
		b = bytes.TrimRight(b, "\x00")
		if !utf8.Valid(b) { // newer programs write UTF-8 here
			b, _ = p.page.NewDecoder().Bytes(b)
		}
		return string(b)
	}
	return ""
}

// msgTime finds a time property (type 0040, a FILETIME) in the storage's fixed-size property stream; the
// top-level message's stream has a 32-byte header, then 16-byte entries.
func msgTime(f *oleFile, kids []int, ids ...uint16) string {
	for _, c := range kids {
		if !strings.EqualFold(f.entries[c].name, "__properties_version1.0") {
			continue
		}
		s := f.streamAtMax(c, 1<<20) // tens of thousands of properties: no message has more
		for _, id := range ids {
			for off := 32; off+16 <= len(s); off += 16 {
				tag := binary.LittleEndian.Uint32(s[off:])
				if tag>>16 != uint32(id) || tag&0xFFFF != 0x0040 {
					continue
				}
				ft := int64(binary.LittleEndian.Uint64(s[off+8:]))
				if ft <= 0 {
					continue
				}
				// FILETIME counts 100 ns steps from 1601; Unix time starts 11644473600 seconds later.
				t := time.Unix(ft/10_000_000-11644473600, 0).UTC()
				if t.Year() > 1980 && t.Year() < 3000 {
					return t.Format("2006-01-02 15:04 UTC")
				}
			}
		}
		break // a file can list one large stream many times
	}
	return ""
}

func msgText(data []byte) (string, error) {
	f, err := openOLE(data)
	if err != nil {
		return "", errors.New(strings.Replace(err.Error(), "an Office 97-2003 file", "an Outlook message", 1))
	}
	top := f.children(0)
	page := msgPage(f, top)
	root := msgProps(f, top, page)
	if len(root.idx) == 0 {
		return "", errors.New("not an Outlook message (no message properties)")
	}
	from := msgString(root, "0C1A", msgMaxHeader)
	addr := msgString(root, "5D01", msgMaxHeader) // the sender's SMTP address; 0C1F may be an Exchange path instead
	if addr == "" {
		if a := msgString(root, "0C1F", msgMaxHeader); strings.Contains(a, "@") {
			addr = a
		}
	}
	if addr != "" && !strings.Contains(from, addr) {
		from = strings.TrimSpace(from + " <" + addr + ">")
	}
	var attach []string
	named := 0  // bytes of attachment names kept
	walked := 0 // directory entries visited in attachment storages: a damaged tree can share one subtree between many
	for _, c := range top {
		e := f.entries[c]
		if e.typ != 1 || !strings.HasPrefix(strings.ToLower(e.name), "__attach_version1.0_") {
			continue
		}
		kids := f.children(c)
		if walked += len(kids); walked > len(f.entries)+64 || len(attach) >= 500 || named > msgMaxNames {
			break
		}
		p := msgProps(f, kids, page)
		name := msgString(p, "3707", msgMaxName) // long file name, then short, then display name
		if name == "" {
			name = msgString(p, "3704", msgMaxName)
		}
		if name == "" {
			name = msgString(p, "3001", msgMaxName)
		}
		if name == "" {
			name = "unnamed attachment"
		}
		attach = append(attach, name)
		named += len(name)
	}
	var b strings.Builder
	mailHead(&b, from, msgString(root, "0E04", msgMaxHeader), msgString(root, "0E03", msgMaxHeader), msgTime(f, top, 0x0039, 0x0E06), msgString(root, "0037", msgMaxHeader), attach)
	body := msgString(root, "1000", msgMaxBody)
	if strings.TrimSpace(body) == "" {
		h := msgString(root, "1013", msgMaxHTMLBody)
		if h == "" {
			b, _ := root.raw("10130102", msgMaxHTMLBody)
			h = string(b) // HTML body as bytes, in the message's code page (UTF-8 in practice)
		}
		body = htmlToText(pageText([]byte(h), ""))
	}
	if rtf, ok := root.raw("10090102", msgMaxBody); strings.TrimSpace(body) == "" && ok {
		plain := rtfUnpack(rtf)
		if body, err = rtfText(plain); err != nil || len(plain) == 0 {
			body = "(The message text could not be read.)"
		}
	}
	b.WriteString("\n" + strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n")) + "\n")
	return b.String(), nil
}

// rtfPrimer is what the dictionary of a compressed RTF text starts with.
const rtfPrimer = `{\rtf1\ansi\mac\deff0\deftab720{\fonttbl;}{\f0\fnil \froman \fswiss \fmodern \fscript \fdecor MS Sans SerifSymbolArialTimes New RomanCourier{\colortbl\red0\green0\blue0` +
	"\r\n" + `\par \pard\plain\f0\fs20\b\i\u\tab\tx`

// rtfUnpack undoes Outlook's compression of RTF (MS-OXRTFCP): letters, and references to text in the last 4096 bytes. A
// damaged text gives what came before the damage.
func rtfUnpack(b []byte) []byte {
	if len(b) < 16 {
		return nil
	}
	size, kind := binary.LittleEndian.Uint32(b[4:]), binary.LittleEndian.Uint32(b[8:])
	b = b[16:]
	if kind == 0x414C454D { // "MELA": not compressed
		return b[:min(uint64(len(b)), uint64(size))]
	}
	var dict [4096]byte
	at := copy(dict[:], rtfPrimer)
	var out []byte
	put := func(c byte) {
		out = append(out, c)
		dict[at] = c
		at = (at + 1) % len(dict)
	}
	for len(b) > 0 && len(out) < msgMaxBody {
		flags := b[0]
		b = b[1:]
		for i := 0; i < 8 && len(b) > 0; i++ {
			if flags>>i&1 == 0 {
				put(b[0])
				b = b[1:]
				continue
			}
			if len(b) < 2 {
				return out
			}
			from, n := int(b[0])<<4|int(b[1]>>4), int(b[1]&0x0F)+2
			b = b[2:]
			if from == at {
				return out
			}
			for range n {
				put(dict[from])
				from = (from + 1) % len(dict)
			}
		}
	}
	return out
}

// ---- .mbox ----

const maxMboxMessages = 500

// mboxText reads a mailbox file (.mbox, as Thunderbird, Apple Mail and Gmail's export write it): messages start
// at a line beginning "From " (after a blank line, or at the top), and a body line that begins "From " is written
// ">From ". Each message is read like an .eml under [message N]. It returns the text and the number of messages.
func mboxText(data []byte, maxText int) (string, int, error) {
	if !bytes.HasPrefix(data, []byte("From ")) {
		return "", 0, errors.New("not a mailbox file (it does not start with a \"From \" line)")
	}
	var msgs [][]byte
	start := 0
	for i := 0; i < len(data); {
		j := bytes.IndexByte(data[i:], '\n')
		next := len(data)
		if j >= 0 {
			next = i + j + 1
		}
		if i > 0 && bytes.HasPrefix(data[i:], []byte("From ")) && (i < 2 || data[i-2] == '\n' || (i >= 3 && data[i-2] == '\r' && data[i-3] == '\n')) {
			msgs = append(msgs, data[start:i])
			start = i
		}
		i = next
	}
	msgs = append(msgs, data[start:])
	var b strings.Builder
	n := 0
	for _, m := range msgs {
		if b.Len() >= maxText || n >= maxMboxMessages {
			fmt.Fprintf(&b, "\n…(%d more messages not read)\n", len(msgs)-n)
			break
		}
		n++
		if k := bytes.IndexByte(m, '\n'); k >= 0 { // drop the "From sender date" separator line
			m = m[k+1:]
		}
		m = bytes.ReplaceAll(m, []byte("\n>From "), []byte("\nFrom "))
		t, err := emlTextDepth(m, 0)
		if err != nil {
			t = "(this message could not be read: " + err.Error() + ")\n"
		}
		fmt.Fprintf(&b, "\n[message %d]\n%s", n, t)
	}
	return strings.TrimSpace(b.String()), len(msgs), nil
}
