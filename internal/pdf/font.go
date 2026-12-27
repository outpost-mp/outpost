package pdf

import (
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

// Letters returns the text of each code of a font of single-byte codes, as far as its encoding tells.
func Letters(font Value) (out [256]string) {
	enc := font.Key("Encoding")
	base := enc.Name()
	if enc.Kind() == Dict {
		base = enc.Key("BaseEncoding").Name()
	}
	table := &standardEncoding
	kind, face := font.Key("Subtype").Name(), font.Key("BaseFont").Name()
	dingbats := strings.HasSuffix(face, "ZapfDingbats")
	var own map[int]string // the names in the font itself
	switch base {
	case "WinAnsiEncoding":
		table = &winAnsiEncoding
	case "MacRomanEncoding":
		table = &macRomanEncoding
	default:
		// The font's own order, which only the font itself knows. A TrueType font is most often in that of Windows, and the
		// glyphs of a Type 3 font are drawings that have no standard order.
		if kind == "TrueType" || kind == "Type3" {
			table = &winAnsiEncoding
		}
		if _, name, ok := strings.Cut("+"+face, "+Symbol"); ok && !strings.Contains(name, "Neu") {
			table = &symbolEncoding
		}
		if dingbats {
			table = &dingbatsEncoding
		}
		if kind == "Type1" || kind == "MMType1" {
			own = fontProgramNames(font.Key("FontDescriptor").Key("FontFile"))
		}
	}
	text := func(code int, name string) string {
		if dingbats && dingbatNames[name] != 0 {
			return string(dingbatNames[name])
		}
		if s := glyphText(name); s != "" {
			return s
		}
		if len(name) > 1 && code >= 0x80 && name[1:] == strconv.Itoa(code) && winAnsiEncoding[code] != utf8.RuneError { // "a228", "c228": just the code
			return string(winAnsiEncoding[code])
		}
		return ""
	}
	for i, r := range table {
		if r != 0 && r != utf8.RuneError {
			out[i] = string(r)
		} else {
			out[i] = string(rune(i))
		}
	}
	for code, name := range own {
		if s := text(code, name); s != "" {
			out[code] = s
		}
	}
	n := 0
	diff := enc.Key("Differences")
	for i := 0; i < min(diff.Len(), 1<<12); i++ {
		switch x := diff.Index(i); x.Kind() {
		case Integer:
			n = int(x.Int64())
		case Name:
			if n >= 0 && n < 256 {
				if s := text(n, x.Name()); s != "" {
					out[n] = s
				}
			}
			n++
		}
	}
	return out
}

// fontProgramNames reads the names that a Type 1 font gives its codes, from the readable part it begins with. TeX writes its
// own fonts without any other word about them: "fi", "ff" and the bullet of a list are at codes of their own there, and
// "efficient" was read as "e\x0ecient".
func fontProgramNames(program Value) map[int]string {
	if program.Kind() != Stream {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(program.Reader(), 64<<10))
	head, _, _ := strings.Cut(string(data), "eexec")
	_, head, ok := strings.Cut(head, "/Encoding")
	if !ok {
		return nil
	}
	names := map[int]string{}
	words := strings.Fields(strings.ReplaceAll(head, "/", " /")) // some write "dup 45/hyphen put"
	for i, w := range words {
		if w == "def" { // also of "StandardEncoding def"
			break
		}
		if w != "dup" || i+2 >= len(words) {
			continue
		}
		code, err := strconv.Atoi(words[i+1])
		if name, isName := strings.CutPrefix(words[i+2], "/"); err == nil && isName && code >= 0 && code < 256 {
			names[code] = name
		}
	}
	return names
}

// texNames are glyphs of TeX's fonts whose names are not in the common list.
var texNames = map[string]rune{"epsilon1": 'ϵ', "prime": '′', "star": '⋆', "visiblespace": '␣', "hyphenminus": '-'}

// glyphText is what the glyph of a name stands for, "" when the name does not tell.
func glyphText(name string) string {
	if r := nameToRune[name]; r != 0 {
		return string(r)
	}
	name, _, _ = strings.Cut(name, ".") // "a.sc", "one.oldstyle"
	if r := nameToRune[name]; r != 0 {
		return string(r)
	}
	if hex, ok := strings.CutPrefix(name, "uni"); ok && len(hex) >= 4 && len(hex)%4 == 0 && len(hex) <= 32 {
		var b strings.Builder
		for ; len(hex) >= 4; hex = hex[4:] {
			n, err := strconv.ParseUint(hex[:4], 16, 16)
			if err != nil {
				return ""
			}
			b.WriteRune(rune(n))
		}
		return b.String()
	}
	if hex, ok := strings.CutPrefix(name, "u"); ok && len(hex) >= 4 && len(hex) <= 6 {
		if n, err := strconv.ParseUint(hex, 16, 21); err == nil {
			return string(rune(n))
		}
	}
	if r := texNames[name]; r != 0 {
		return string(r)
	}
	for _, size := range []string{"Bigg", "bigg", "Big", "big", "display", "text"} { // "summationdisplay", "parenleftbig"
		if plain, ok := strings.CutSuffix(name, size); ok && nameToRune[plain] != 0 {
			return string(nameToRune[plain])
		}
	}
	if strings.Contains(name, "_") { // "f_f_i"
		var b strings.Builder
		for _, part := range strings.Split(name, "_") {
			s := ""
			if part != "" {
				s = glyphText(part)
			}
			if s == "" {
				return ""
			}
			b.WriteString(s)
		}
		return b.String()
	}
	return ""
}

// A Charset is the known order of codes that a font of many letters uses.
type Charset struct {
	enc   encoding.Encoding // nil for UTF-16
	four  bool              // codes of four bytes, too
	kana  bool              // single bytes from A1 to DF are letters
	first byte              // a first byte of a longer code is at least this
	own   *codeMap          // the file brings its own
	same  bool              // the codes are both the letters and the glyphs
}

// A codeMap is an order of codes written into the file: how long each code is, and which glyph it stands for.
type codeMap struct {
	spaces []codeRange
	ranges []codeRange
	known  map[string]int // glyphs looked up before: a long document asks for the same few thousand all the time
}

type codeRange struct {
	low, high string
	glyph     int
}

const maxCodeRanges = 1 << 16

// readCodeMap reads the ranges of a CMap stream, or gives nil when it has none.
func readCodeMap(v Value) *codeMap {
	m := &codeMap{}
	Interpret(v.Reader(), func(stk *Stack, op string) {
		args := stk.stack
		stk.stack = nil
		size := 3
		switch op {
		case "endcodespacerange", "endcidchar":
			size = 2
		case "endcidrange":
		default:
			return
		}
		for ; len(args) >= size && len(m.spaces)+len(m.ranges) < maxCodeRanges; args = args[size:] {
			r := codeRange{low: args[0].RawString(), high: args[1].RawString()}
			switch op {
			case "endcodespacerange":
				if n := len(r.low); n > 0 && n <= 4 && len(r.high) == n {
					m.spaces = append(m.spaces, r)
				}
				continue
			case "endcidchar":
				r.high, r.glyph = r.low, int(args[1].Int64())
			default:
				r.glyph = int(args[2].Int64())
			}
			m.ranges = append(m.ranges, r)
		}
	})
	if len(m.spaces) == 0 {
		return nil
	}
	return m
}

// next is the length of the first code of s, and its glyph.
func (m *codeMap) next(s string) (n, glyph int) {
	n = len(m.spaces[0].low)
found:
	for size := 1; size <= min(4, len(s)); size++ {
		for _, r := range m.spaces {
			if len(r.low) == size && inRange(s[:size], r) {
				n = size
				break found
			}
		}
	}
	n = min(n, len(s))
	code := s[:n]
	number := func(s string) (x int) {
		for _, c := range []byte(s) {
			x = x<<8 | int(c)
		}
		return x
	}
	if glyph, ok := m.known[code]; ok {
		return n, glyph
	}
	for _, r := range m.ranges {
		if len(r.low) == n && len(r.high) == n && r.low <= code && code <= r.high {
			glyph = r.glyph + number(code) - number(r.low)
			break
		}
	}
	if m.known == nil {
		m.known = map[string]int{}
	}
	if len(m.known) < maxCodeRanges {
		m.known[strings.Clone(code)] = glyph
	}
	return n, glyph
}

// inRange: each byte of a code is between those of the range.
func inRange(code string, r codeRange) bool {
	for i := range len(code) {
		if code[i] < r.low[i] || code[i] > r.high[i] {
			return false
		}
	}
	return true
}

// CharsetOf returns the order of codes named by a font's encoding, or nil for one that says nothing about letters.
func CharsetOf(font Value) *Charset {
	if strings.HasPrefix(font.Key("ToUnicode").Name(), "Identity") { // where the table from codes to letters should be
		return &Charset{same: true}
	}
	enc := font.Key("Encoding")
	strm := enc
	if enc.Kind() == Stream {
		enc = enc.Key("CMapName")
	}
	name := strings.TrimSuffix(strings.TrimSuffix(enc.Name(), "-H"), "-V")
	switch {
	case strings.HasSuffix(name, "-UCS2"), strings.HasSuffix(name, "-UTF16"), strings.HasSuffix(name, "-UCS2-HW"):
		return &Charset{}
	case strings.Contains(name, "RKSJ"):
		return &Charset{enc: japanese.ShiftJIS, kana: true, first: 0x81}
	case name == "EUC":
		return &Charset{enc: japanese.EUCJP, first: 0x8E}
	case name == "GB-EUC", name == "GBpc-EUC", name == "GBK-EUC", name == "GBKp-EUC":
		return &Charset{enc: simplifiedchinese.GBK, first: 0x81}
	case name == "GBK2K":
		return &Charset{enc: simplifiedchinese.GB18030, four: true, first: 0x81}
	case strings.Contains(name, "-B5"), name == "B5pc":
		return &Charset{enc: traditionalchinese.Big5, first: 0x81}
	case strings.HasPrefix(name, "KSC") && !strings.Contains(name, "Johab"):
		return &Charset{enc: korean.EUCKR, first: 0x81}
	}
	if strm.Kind() == Stream {
		if m := readCodeMap(strm); m != nil {
			return &Charset{own: m}
		}
	}
	return nil
}

// Next takes the first code off s: its length, its text, and the number of its glyph, by which the widths are listed, or
// -1 when that is not known.
func (c *Charset) Next(s string) (n int, text string, glyph int) {
	if c.own != nil {
		n, glyph = c.own.next(s)
		return n, string(utf8.RuneError), glyph
	}
	n, text = c.known(s)
	if c.same && n == 2 {
		return n, text, int(s[0])<<8 | int(s[1])
	}
	return n, text, -1
}

func (c *Charset) known(s string) (n int, text string) {
	if c.enc == nil {
		n = min(2, len(s))
		if n == 2 && s[0] >= 0xD8 && s[0] < 0xDC && len(s) >= 4 {
			n = 4
		}
		return n, utf16Decode(s[:n])
	}
	n = 1
	if s[0] >= c.first && !(c.kana && s[0] >= 0xA0 && s[0] <= 0xDF) && len(s) >= 2 {
		n = 2
		if c.four && s[1] >= '0' && s[1] <= '9' && len(s) >= 4 {
			n = 4
		}
	}
	text, err := c.enc.NewDecoder().String(s[:n])
	if err != nil {
		text = string(utf8.RuneError)
	}
	return n, text
}

// standardEncoding is the order of codes of a font that names no other. See PDF 32000-1:2008, D.2.
var standardEncoding = func() (t [256]rune) {
	for i := ' '; i <= '~'; i++ {
		t[i] = i
	}
	t['\''], t['`'] = '’', '‘'
	i := 0xA1
	for _, r := range "¡¢£⁄¥ƒ§¤'“«‹›\uFB01\uFB02\x00–†‡·\x00¶•‚„”»…‰\x00¿\x00`´ˆ˜¯˘˙¨\x00˚¸\x00˝˛ˇ—" {
		t[i] = r
		i++
	}
	for i, r := range map[int]rune{0xE1: 'Æ', 0xE3: 'ª', 0xE8: 'Ł', 0xE9: 'Ø', 0xEA: 'Œ', 0xEB: 'º', 0xF1: 'æ', 0xF5: 'ı', 0xF8: 'ł', 0xF9: 'ø', 0xFA: 'œ', 0xFB: 'ß'} {
		t[i] = r
	}
	return t
}()

// symbolEncoding is that of the font Symbol, D.5.
var symbolEncoding = func() (t [256]rune) {
	i := ' '
	for _, r := range " !∀#∃%&∋()∗+,−./0123456789:;<=>?≅ΑΒΧ∆ΕΦΓΗΙϑΚΛΜΝΟΠΘΡΣΤΥςΩΞΨΖ[∴]⊥_‾αβχδεφγηιϕκλμνοπθρστυϖωξψζ{|}∼" {
		t[i] = r
		i++
	}
	i = 0xA0
	for _, r := range "€ϒ′≤⁄∞ƒ♣♦♥♠↔←↑→↓°±″≥×∝∂•÷≠≡≈…⏐⎯↵ℵℑℜ℘⊗⊕∅∩∪⊃⊇⊄⊂⊆∈∉∠∇®©™∏√⋅¬∧∨⇔⇐⇑⇒⇓◊〈®©™∑" {
		t[i] = r
		i++
	}
	t[0xF1] = '〉'
	t[0xF2] = '∫'
	return t
}()

// The signs of the font ZapfDingbats, D.6, in the order of their codes, and the names of their glyphs. Forms tick their
// boxes with it, and older programs take the bullets of a list from it: a tick is at the code of "4", a bullet at that of "l".
const (
	dingbats   = "✁✂✃✄☎✆✇✈✉☛☞✌✍✎✏✐✑✒✓✔✕✖✗✘✙✚✛✜✝✞✟✠✡✢✣✤✥✦✧★✩✪✫✬✭✮✯✰✱✲✳✴✵✶✷✸✹✺✻✼✽✾✿❀❁❂❃❄❅❆❇❈❉❊❋●❍■❏❐❑❒▲▼◆❖◗❘❙❚❛❜❝❞❨❩❪❫❬❭❮❯❰❱❲❳❴❵❡❢❣❤❥❦❧♣♦♥♠①②③④⑤⑥⑦⑧⑨⑩❶❷❸❹❺❻❼❽❾❿➀➁➂➃➄➅➆➇➈➉➊➋➌➍➎➏➐➑➒➓➔→↔↕➘➙➚➛➜➝➞➟➠➡➢➣➤➥➦➧➨➩➪➫➬➭➮➯➱➲➳➴➵➶➷➸➹➺➻➼➽➾"
	dingbatIDs = "a1 a2 a202 a3 a4 a5 a119 a118 a117 a11 a12 a13 a14 a15 a16 a105 a17 a18 a19 a20 a21 a22 a23 a24 a25 a26 a27 " +
		"a28 a6 a7 a8 a9 a10 a29 a30 a31 a32 a33 a34 a35 a36 a37 a38 a39 a40 a41 a42 a43 a44 a45 a46 a47 a48 a49 a50 " +
		"a51 a52 a53 a54 a55 a56 a57 a58 a59 a60 a61 a62 a63 a64 a65 a66 a67 a68 a69 a70 a71 a72 a73 a74 a203 a75 a204 " +
		"a76 a77 a78 a79 a81 a82 a83 a84 a97 a98 a99 a100 a89 a90 a93 a94 a91 a92 a205 a85 a206 a86 a87 a88 a95 a96 " +
		"a101 a102 a103 a104 a106 a107 a108 a112 a111 a110 a109 a120 a121 a122 a123 a124 a125 a126 a127 a128 a129 a130 " +
		"a131 a132 a133 a134 a135 a136 a137 a138 a139 a140 a141 a142 a143 a144 a145 a146 a147 a148 a149 a150 a151 a152 " +
		"a153 a154 a155 a156 a157 a158 a159 a160 a161 a163 a164 a196 a165 a192 a166 a167 a168 a169 a170 a171 a172 a173 " +
		"a162 a174 a175 a176 a177 a178 a179 a193 a180 a199 a181 a200 a182 a201 a183 a184 a197 a185 a194 a198 a186 a195 " +
		"a187 a188 a189 a190 a191"
)

var dingbatsEncoding, dingbatNames = func() (t [256]rune, names map[string]rune) {
	names = map[string]rune{}
	ids := strings.Fields(dingbatIDs)
	signs := []rune(dingbats)
	t[' '] = ' '
	for _, codes := range [][2]int{{33, 126}, {128, 141}, {161, 239}, {241, 254}} {
		for i := codes[0]; i <= codes[1]; i++ {
			t[i], names[ids[0]] = signs[0], signs[0]
			signs, ids = signs[1:], ids[1:]
		}
	}
	return t, names
}()
