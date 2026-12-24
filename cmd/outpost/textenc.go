package main

// Text files that are not UTF-8. Excel saves a "CSV (Comma delimited)" in the code page of the country Windows is set to,
// Notepad's "Unicode" is UTF-16, and plenty of older mail, pages and zip files name their code page or do not. Such a file
// used to be refused, or read with every letter that is not English left out.

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"mime"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

// encSample is how much of a file is looked at to tell its encoding.
const encSample = 64 << 10

// decodeText turns a text file into UTF-8. charset is what the file's surroundings call its encoding ("" when nothing does).
// enc is the encoding it was read from, "" for UTF-8. ok is false for what is no text.
func decodeText(b []byte, charset string) (text, enc string, ok bool) {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		b = b[3:]
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		return decodeUTF16(b[2:], false)
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		return decodeUTF16(b[2:], true)
	}
	e, name := namedEncoding(charset)
	if e != nil {
		if out, err := e.NewDecoder().Bytes(b); err == nil {
			return string(out), name, true
		}
	}
	head := b[:min(len(b), encSample)]
	if zeros := bytes.Count(head, []byte{0}); zeros > 0 {
		// UTF-16 without a mark at its start: in most text every other byte is the high half of a plain character.
		even := 0
		for i := 0; i < len(head); i += 2 {
			if head[i] == 0 {
				even++
			}
		}
		if len(b)%2 == 0 && zeros > len(head)/5 && (even == 0 || even == zeros) {
			return decodeUTF16(b, even > 0)
		}
		return "", "", false
	}
	if utf8.Valid(b) {
		return string(b), "", true
	}
	if whole := b[:len(b)-halfRune(b)]; len(whole) < len(b) && utf8.Valid(whole) && slices.ContainsFunc(whole, func(c byte) bool { return c >= 0x80 }) {
		return string(whole), "", true // cut off in the middle of its last character
	}
	if name == "utf-8" || name == "utf8" || mostlyUTF8(b) {
		return strings.ToValidUTF8(string(b), "\uFFFD"), "", true
	}
	if first := slices.IndexFunc(b, func(c byte) bool { return c >= 0x80 }); first > 1000 { // nothing but English before: look there
		head = b[first-1000:]
		head = head[:min(len(head), encSample)]
	}
	for _, c := range head {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\f' && c != 0x1B || c == 0x7F {
			return "", "", false
		}
	}
	e, name = guessEncoding(head)
	if e == nil {
		return "", "", false
	}
	out, err := e.NewDecoder().Bytes(b)
	if err != nil {
		return "", "", false
	}
	return string(out), name, true
}

// mostlyUTF8 says whether b is UTF-8 with some damage: other encodings hardly ever make a character of it by chance.
func mostlyUTF8(b []byte) bool {
	good, bad := 0, 0
	for i := 0; i < len(b); {
		if b[i] < 0x80 {
			i++
			continue
		}
		r, n := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && n == 1 {
			bad++
		} else {
			good++
		}
		i += n
	}
	return good > bad
}

// decodeUTF16 also turns down what only looks like UTF-16 from its first bytes.
func decodeUTF16(b []byte, big bool) (text, enc string, ok bool) {
	if len(b)%2 != 0 {
		return "", "", false
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		if big {
			u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		} else {
			u[i] = uint16(b[2*i+1])<<8 | uint16(b[2*i])
		}
	}
	text = string(utf16.Decode(u))
	if strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 && !strings.ContainsRune("\t\n\v\f\r\x1a", r) }) || strings.Count(text, "\uFFFD")*20 > len(u) {
		return "", "", false
	}
	return text, "UTF-16", true
}

// encNames are the encodings mail and web pages name, by the names they use. (The library's own list of names brings a
// megabyte of language tables along.)
var encNames = map[string]encoding.Encoding{}

func init() {
	for names, e := range map[string]encoding.Encoding{
		"windows-1252 cp1252 iso-8859-1 iso8859-1 latin1 latin-1": charmap.Windows1252,
		"ibm850 cp850":                          charmap.CodePage850,
		"iso-8859-15 latin-9":                   charmap.ISO8859_15,
		"windows-1250 cp1250":                   charmap.Windows1250,
		"iso-8859-2 latin2":                     charmap.ISO8859_2,
		"windows-1251 cp1251":                   charmap.Windows1251,
		"iso-8859-5":                            charmap.ISO8859_5,
		"koi8-r":                                charmap.KOI8R,
		"koi8-u":                                charmap.KOI8U,
		"ibm866 cp866":                          charmap.CodePage866,
		"windows-1253 cp1253 iso-8859-7 greek":  charmap.Windows1253,
		"windows-1254 cp1254 iso-8859-9 latin5": charmap.Windows1254,
		"windows-1255 cp1255 iso-8859-8 iso-8859-8-i":         charmap.Windows1255,
		"windows-1256 cp1256":                                 charmap.Windows1256,
		"iso-8859-6":                                          charmap.ISO8859_6,
		"windows-1257 cp1257 iso-8859-13":                     charmap.Windows1257,
		"windows-1258 cp1258":                                 charmap.Windows1258,
		"windows-874 cp874 tis-620 iso-8859-11":               charmap.Windows874,
		"shift_jis shift-jis sjis x-sjis windows-31j cp932":   japanese.ShiftJIS,
		"euc-jp x-euc-jp":                                     japanese.EUCJP,
		"iso-2022-jp":                                         japanese.ISO2022JP,
		"euc-kr ks_c_5601-1987 ksc5601 cp949 uhc windows-949": korean.EUCKR,
		"gb18030 gbk gb2312 x-gbk cp936":                      simplifiedchinese.GB18030,
		"hz-gb-2312":                                          simplifiedchinese.HZGB2312,
		"big5 big5-hkscs cp950 x-x-big5":                      traditionalchinese.Big5,
	} {
		for _, n := range strings.Fields(names) {
			encNames[n] = e
		}
	}
}

// namedEncoding looks up an encoding by such a name; nil for UTF-8, ASCII and names that are not in the list.
func namedEncoding(charset string) (encoding.Encoding, string) {
	charset = strings.Trim(strings.ToLower(strings.TrimSpace(charset)), `"'`)
	return encNames[charset], charset
}

// alphabet is a one-byte encoding, with the letters that make up most of a text in it, the most used first.
type alphabet struct {
	enc    encoding.Encoding
	name   string
	common string
	latin  bool // its letters stand alone between English ones
}

var alphabets = []alphabet{
	{charmap.Windows1252, "windows-1252", "éèàùçäöüßñãõêâôîáíóúåæøÉÀÜÖÄ’‘“”–…€°«»", true}, // first: it wins a tie
	{charmap.Windows1250, "windows-1250", "ąćęłńóśźżčřšžýěůőűťďáíéúöüŁŚŻČŘŠŽ’„”–", true},
	{charmap.Windows1254, "windows-1254", "ğışİŞçöüÇÖÜâî’“”–", true},
	{charmap.CodePage850, "ibm850", "éèàùçäöüßñêâôîáíóúåæÉÜÖÄ", true}, // names in zip files from Windows
	{charmap.Windows1251, "windows-1251", "оеаинтсрвлкмдпуяыьгзбчйхжшюцщфэъіїєґ", false},
	{charmap.KOI8R, "koi8-r", "оеаинтсрвлкмдпуяыьгзбчйхжшюцщфэъ", false},
	{charmap.CodePage866, "ibm866", "оеаинтсрвлкмдпуяыьгзбчйхжшюцщфэъ", false},
	{charmap.Windows1253, "windows-1253", "αοιετσνηρυπκμλάίόέήώςγδχωθβφ", false},
	{charmap.Windows1255, "windows-1255", "יוהלאמתרבשנדחקעפצסכגטזםןךףץ", false},
	{charmap.Windows1256, "windows-1256", "اليمنرتبهوعدسفكقحجطصشخةىأإآءئؤثذزضظغ", false},
	{charmap.Windows874, "windows-874", "านรเกอทมยลว่้ีัิงสดตหคขพบปจใไโแำะุูธณญชศ์ผ", false},
}

// guessEncoding works out what a text that is not UTF-8 is written in, from its first part; nil when nothing fits.
func guessEncoding(b []byte) (encoding.Encoding, string) {
	high, runs, touch, inHigh := 0, 0, 0, false
	english := func(i int) bool { return i >= 0 && i < len(b) && (b[i]|0x20 >= 'a' && b[i]|0x20 <= 'z') }
	for i, c := range b {
		if c >= 0x80 {
			high++
			if !inHigh {
				runs++
				if english(i - 1) {
					touch++
				}
			}
		}
		if inHigh && english(i) {
			touch++
		}
		inHigh = c >= 0x80
	}
	if high == 0 {
		return nil, ""
	}
	// In French or Polish the odd bytes stand alone among English letters; elsewhere whole words are made of them.
	alone := high*10 < runs*14 && high*3 < len(b)
	if !alone {
		if e, name := guessAsian(b); e != nil {
			return e, name
		}
	}
	latin := alone || touch >= runs // most odd bytes are inside words with English letters
	var pick *alphabet
	top := 0
	for i := range alphabets {
		a := &alphabets[i]
		if a.latin != latin {
			continue
		}
		out, _ := a.enc.NewDecoder().Bytes(b)
		hits := 0 // more for a small letter than for a capital one, and more for the most used letters
		for _, r := range string(out) {
			if r < 0x80 {
				continue
			}
			at, small := strings.IndexRune(a.common, r), 2
			if at < 0 && !a.latin {
				at, small = strings.IndexRune(a.common, unicode.ToLower(r)), 1
			}
			switch {
			case at < 0:
			case at < 24 || a.latin: // 24 bytes: the first twelve letters
				hits += 2 + 2*small
			default:
				hits += small
			}
		}
		if hits > top {
			pick, top = a, hits
		}
	}
	switch {
	case pick != nil && top >= 2*high:
		return pick.enc, pick.name
	case latin:
		return charmap.Windows1252, "windows-1252"
	}
	return nil, ""
}

// guessAsian tries the encodings that write a character as two bytes. Text in another encoding soon has a pair that does
// not exist in them.
func guessAsian(b []byte) (encoding.Encoding, string) {
	type count struct{ bad, all, kana, half, hangul, han int }
	look := func(e encoding.Encoding) (c count) {
		out, _ := e.NewDecoder().Bytes(b)
		s := string(out)
		if len(b) == encSample { // the sample can end in the middle of a character
			s = strings.TrimRight(s, "\uFFFD")
		}
		for _, r := range s {
			if r < 0x80 {
				continue
			}
			c.all++
			switch {
			case r == utf8.RuneError || unicode.Is(unicode.Co, r):
				c.bad++
			case r >= 0x3041 && r <= 0x30FF:
				c.kana++
			case r >= 0xFF61 && r <= 0xFF9F:
				c.half++
			case r >= 0xAC00 && r <= 0xD7A3:
				c.hangul++
			case unicode.Is(unicode.Han, r):
				c.han++
			}
		}
		return c
	}
	if c := look(japanese.ShiftJIS); c.bad == 0 && c.kana*8 >= c.all && c.half*5 <= c.all {
		return japanese.ShiftJIS, "shift_jis"
	}
	if c := look(japanese.EUCJP); c.bad == 0 && c.kana*8 >= c.all {
		return japanese.EUCJP, "euc-jp"
	}
	if c := look(korean.EUCKR); c.bad == 0 && c.hangul*10 >= c.all*8 {
		return korean.EUCKR, "euc-kr"
	}
	// The second byte of a Traditional Chinese character is often an ASCII one, in Simplified Chinese hardly ever.
	pairs, low := 0, 0
	for i := 0; i+1 < len(b); i++ {
		if b[i] >= 0x81 {
			if pairs++; b[i+1] < 0x80 {
				low++
			}
			i++
		}
	}
	if c := look(traditionalchinese.Big5); low*7 > pairs && c.bad == 0 && c.han*2 >= c.all {
		return traditionalchinese.Big5, "big5"
	}
	if c := look(simplifiedchinese.GB18030); c.bad == 0 && c.han*2 >= c.all {
		return simplifiedchinese.GB18030, "gb18030"
	}
	return nil, ""
}

// readZipNames turns the names in a zip into text. Windows writes them in its own code page when it can, and says so nowhere;
// some programs add the UTF-8 name in an extra field. All names of a zip are in one encoding, and together they tell more
// about it than each alone.
func readZipNames(zr *zip.Reader) {
	var old []*zip.File
	var all []byte
	for _, f := range zr.File {
		if name, ok := zipExtraName(f); ok {
			f.Name = name
		} else if !utf8.ValidString(f.Name) {
			old = append(old, f)
			if len(all) < encSample {
				all = append(append(all, f.Name...), '\n')
			}
		}
	}
	if len(old) == 0 {
		return
	}
	_, enc, _ := decodeText(all, "")
	for _, f := range old {
		if text, _, ok := decodeText([]byte(f.Name), enc); ok {
			f.Name = text
		}
		f.Name = strings.ToValidUTF8(f.Name, "_")
	}
}

func zipExtraName(f *zip.File) (string, bool) {
	const unicodePath = 0x7075
	for x := f.Extra; len(x) >= 4; {
		id, size := binary.LittleEndian.Uint16(x), int(binary.LittleEndian.Uint16(x[2:]))
		if x = x[4:]; size > len(x) {
			break
		}
		if id == unicodePath && size > 5 && x[0] == 1 && binary.LittleEndian.Uint32(x[1:]) == crc32.ChecksumIEEE([]byte(f.Name)) && utf8.Valid(x[5:size]) {
			return string(x[5:size]), true
		}
		x = x[size:]
	}
	return "", false
}

var metaCharset = regexp.MustCompile(`(?i)<meta\s[^>]*?charset\s*=\s*["']?\s*([a-z0-9_:-]+)`)

// pageText is a web page's source as text: in the encoding its server names, or else the page itself.
func pageText(body []byte, contentType string) string {
	_, params, _ := mime.ParseMediaType(contentType)
	charset := params["charset"]
	if charset == "" {
		if m := metaCharset.FindSubmatch(body[:min(len(body), 4096)]); m != nil {
			charset = string(m[1])
		}
	}
	if text, _, ok := decodeText(body, charset); ok {
		return text
	}
	return strings.ToValidUTF8(string(body), "")
}
