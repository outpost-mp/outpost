package pdf

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// file is a one-page PDF. Its objects are the given ones, numbered from 1; tail comes after them.
func file(tail func(offs []int, at int) string, objs ...string) []byte {
	var b strings.Builder
	var offs []int
	b.WriteString("%PDF-1.4\n")
	for i, o := range objs {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	b.WriteString(tail(offs, b.Len()))
	return []byte(b.String())
}

func strm(dict, s string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(s), s)
}

func onePage(content string) []string {
	return []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 << /BaseFont /Helvetica >> >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>", strm("", content)}
}

// table is a correct index, with every place moved by off.
func table(off int) func([]int, int) string {
	return func(offs []int, at int) string {
		s := fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
		for _, o := range offs {
			s += fmt.Sprintf("%010d 00000 n \n", o+off)
		}
		return s + fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, at)
	}
}

func contents(t *testing.T, what string, data []byte) string {
	t.Helper()
	r, err := NewReader(data)
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return ""
	}
	if n := len(r.Pages()); n != 1 {
		t.Errorf("%s: %d pages", what, n)
		return ""
	}
	p := r.Pages()[0]
	if p.Resources().Key("Font").Key("F1").Key("BaseFont").Name() != "Helvetica" {
		t.Errorf("%s: no font", what)
	}
	b, _ := io.ReadAll(Contents(p.V.Key("Contents")))
	return strings.TrimSpace(string(b))
}

// Files that viewers open although something in them is wrong.
func TestDamagedFilesAreRead(t *testing.T) {
	const say = "(Rent is due) Tj"
	good := file(table(0), onePage(say)...)
	none := func([]int, int) string { return "" }
	for what, data := range map[string][]byte{
		"whole":                      good,
		"all places wrong":           file(table(7), onePage(say)...),
		"places far outside":         file(table(1<<30), onePage(say)...),
		"no index":                   file(none, onePage(say)...),
		"bytes before the header":    append([]byte("junk\r\n\r\n"), good...),
		"startxref wrong":            bytes.Replace(good, []byte("startxref\n"), []byte("startxref\n9"), 1),
		"cut after the last object":  good[:bytes.Index(good, []byte("xref"))],
		"a length that is too small": bytes.Replace(good, []byte("/Length 16"), []byte("/Length 3 "), 1),
		"a length that is too large": bytes.Replace(good, []byte("/Length 16"), []byte("/Length 99"), 1),
		"a length that is not there": bytes.Replace(good, []byte("/Length 16"), []byte("/Length 9 0 R"), 1),
		"old Mac line ends":          bytes.ReplaceAll(good, []byte("\n"), []byte("\r")),
	} {
		if got := contents(t, what, data); got != say {
			t.Errorf("%s: %q", what, got)
		}
	}
	// One place of the index is wrong, that of the second page: the pages before it are not listed twice.
	objs := onePage(say)
	objs[1] = strings.Replace(objs[1], "[3 0 R]", "[3 0 R 5 0 R]", 1)
	data := file(func(offs []int, at int) string {
		offs[4] += 5
		return table(0)(offs, at)
	}, append(objs, "<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Second true >>")...)
	r, err := NewReader(data)
	if err != nil || len(r.Pages()) != 2 || r.Pages()[1].V.Key("Second").Kind() != Bool || r.Pages()[0].V.Key("Second").Kind() == Bool {
		t.Errorf("a page not where the index says: %d pages, %v", len(r.Pages()), err)
	}
	for what, data := range map[string][]byte{"nothing": nil, "text": []byte("Rent is due"), "only a header": []byte("%PDF-1.4\n")} {
		if _, err := NewReader(data); err == nil {
			t.Errorf("%s was opened", what)
		}
	}
}

// A changed object is added at the end of a file, with an index of its own that names the older one.
func TestNewestVersionCounts(t *testing.T) {
	base := file(table(0), onePage("(old) Tj")...)
	first := bytes.LastIndex(base, []byte("xref\n0"))
	at := len(base)
	data := append(bytes.Clone(base), "4 0 obj\n"+strm("", "(new) Tj")+"\nendobj\n"...)
	x := len(data)
	data = append(data, fmt.Sprintf("xref\n4 1\n%010d 00000 n \ntrailer\n<< /Size 5 /Root 1 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", at, first, x)...)
	if got := contents(t, "changed", data); got != "(new) Tj" {
		t.Errorf("read %q", got)
	}
	if got := contents(t, "changed, index lost", bytes.ReplaceAll(data, []byte("startxref"), []byte("startxxxx"))); got != "(new) Tj" {
		t.Errorf("without its index read %q", got)
	}
}

// A file for old and new readers has a table that calls some objects deleted, and a stream that says where they are.
func TestIndexForOldAndNewReaders(t *testing.T) {
	objs := onePage("(both) Tj")
	data := file(func(offs []int, at int) string {
		row := func(off int) string { return fmt.Sprintf("%010d 00000 n \n", off) }
		ix := strm("/Type /XRef /Size 7 /Index [4 1] /W [1 4 1] /Root 1 0 R", string([]byte{1, 0, 0, byte(offs[3] >> 8), byte(offs[3]), 0}))
		s := "6 0 obj\n" + ix + "\nendobj\n"
		return s + "xref\n0 5\n0000000000 65535 f \n" + row(offs[0]) + row(offs[1]) + row(offs[2]) + "0000000000 00000 f \n" +
			fmt.Sprintf("trailer\n<< /Size 7 /Root 1 0 R /XRefStm %d >>\nstartxref\n%d\n%%%%EOF\n", at, at+len(s))
	}, objs...)
	if got := contents(t, "both", data); got != "(both) Tj" {
		t.Errorf("read %q", got)
	}
}

func deflate(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

// Newer files keep most objects packed in streams, and the index too.
func TestObjectStreams(t *testing.T) {
	inner := []string{"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 << /BaseFont /Helvetica >> >> >> >>", "<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>"}
	head := fmt.Sprintf("2 0 3 %d ", len(inner[0])+1)
	packed := strm(fmt.Sprintf("/Type /ObjStm /N 2 /First %d /Filter /FlateDecode", len(head)), deflate(head+inner[0]+" "+inner[1]))
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", "null", "null", strm("", "(packed) Tj"), packed}
	build := func(wrong bool) []byte {
		return file(func(offs []int, at int) string {
			var ix bytes.Buffer
			row := func(kind byte, a uint32, c byte) {
				ix.WriteByte(kind)
				_ = binary.Write(&ix, binary.BigEndian, a)
				ix.WriteByte(c)
			}
			row(0, 0, 0)
			row(1, uint32(offs[0]), 0)
			row(2, 5, 0)
			row(2, 5, 1)
			row(1, uint32(offs[3]), 0)
			row(1, uint32(offs[4]), 0)
			if wrong {
				at += 100000
			}
			return "6 0 obj\n" + strm("/Type /XRef /Size 6 /W [1 4 1] /Root 1 0 R /Filter /FlateDecode", deflate(ix.String())) + fmt.Sprintf("\nendobj\nstartxref\n%d\n%%%%EOF\n", at)
		}, objs...)
	}
	for _, wrong := range []bool{false, true} {
		data := build(wrong)
		// Objects 2 and 3 stand in the file as null, too: without an index the later one, in the stream, counts.
		if got := contents(t, fmt.Sprint("index wrong: ", wrong), data); got != "(packed) Tj" {
			t.Errorf("index wrong %v: %q", wrong, got)
		}
	}
}

// The files in testdata were encrypted by pypdf. All but one open without a password, as most encrypted PDFs do.
func TestEncryptedFiles(t *testing.T) {
	for _, name := range []string{"rc4-40", "rc4-128", "aes-128", "aes-256r5", "aes-256"} {
		data, err := os.ReadFile("testdata/" + name + ".pdf")
		if err != nil {
			t.Fatal(err)
		}
		if got := contents(t, name, data); got != "BT /F1 12 Tf 20 100 Td (Rent is due) Tj ET" {
			t.Errorf("%s: %q", name, got)
		}
		r, _ := NewReader(data)
		if got := r.Pages()[0].V.Key("Note").Text(); got != "a string" {
			t.Errorf("%s: a string reads %q", name, got)
		}
		if got := contents(t, name+" without its index", bytes.ReplaceAll(data, []byte("startxref"), []byte("startxxxx"))); !strings.Contains(got, "Rent is due") {
			t.Errorf("%s without its index: %q", name, got)
		}
		for i := range data { // whatever is damaged, it ends
			b := bytes.Clone(data)
			b[i] ^= 0x15
			if r, err := NewReader(b); err == nil {
				for _, p := range r.Pages() {
					_, _ = io.ReadAll(Contents(p.V.Key("Contents")))
				}
			}
		}
	}
	data, _ := os.ReadFile("testdata/secret.pdf")
	if _, err := NewReader(data); !errors.Is(err, ErrPassword) {
		t.Errorf("a file with a password: %v", err)
	}
}

// lzw packs s as PDF writers do: early is the usual way, where codes grow one code before they must.
func lzw(s string, early bool) []byte {
	var out []byte
	var bits uint64
	n, width := 0, 9
	put := func(code int) {
		bits, n = bits<<width|uint64(code), n+width
		for ; n >= 8; n -= 8 {
			out = append(out, byte(bits>>(n-8)))
		}
	}
	codes, next := map[string]int{}, 258
	code := func(s string) int {
		if len(s) == 1 {
			return int(s[0])
		}
		return codes[s]
	}
	put(256)
	cur := ""
	for i := range len(s) {
		if ext := cur + s[i:i+1]; len(ext) == 1 || codes[ext] != 0 {
			cur = ext
			continue
		}
		put(code(cur))
		codes[cur+s[i:i+1]] = next
		next++
		cur = s[i : i+1]
		// The reader is one code behind the writer.
		have := next - 1
		if early {
			have++
		}
		if have >= 1<<width && width < 12 {
			width++
		}
		if next == 4094 {
			put(code(cur))
			put(256)
			codes, next, width, cur = map[string]int{}, 258, 9, ""
		}
	}
	if cur != "" {
		put(code(cur))
	}
	put(257)
	return append(out, byte(bits<<(8-n)))
}

func TestFilters(t *testing.T) {
	read := func(filter, params, data string) string {
		objs := onePage("x")
		objs[3] = strm("/Filter "+filter+" /DecodeParms "+params, data)
		r, err := NewReader(file(table(0), objs...))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Pages()[0].V.Key("Contents").Reader())
		return string(b)
	}
	var long strings.Builder
	for i := range 9000 {
		fmt.Fprintf(&long, "%d of the words ", i*7919%1000)
	}
	raw := deflate("Rent is due")
	for what, c := range map[string][4]string{
		"deflate":                {"/FlateDecode", "null", raw, "Rent is due"},
		"a line end before it":   {"/FlateDecode", "null", "\r\n" + raw, "Rent is due"},
		"without a zlib head":    {"/FlateDecode", "null", raw[2:], "Rent is due"},
		"a wrong checksum":       {"/FlateDecode", "null", raw[:len(raw)-4] + "abcd", "Rent is due"},
		"hex, an odd digit":      {"/ASCIIHexDecode", "null", "52 65 6E7 4 2>99", "Rent "},
		"base 85":                {"/ASCII85Decode", "null", "<~87cURD]\nj7BEbo7~>", "Hello world"},
		"base 85, < at the end":  {"/ASCII85Decode", "null", ";Ipt<~>", "Re C"},
		"runs":                   {"/RunLengthDecode", "null", "\x03Rent\xfe!\x80zz", "Rent!!!"},
		"two filters":            {"[/ASCIIHexDecode /FlateDecode]", "[null null]", fmt.Sprintf("%x>", raw), "Rent is due"},
		"the spec's LZW":         {"/LZWDecode", "null", "\x80\x0B\x60\x50\x22\x0C\x0C\x85\x01", "-----A---B"},
		"long LZW":               {"/LZWDecode", "null", string(lzw(long.String(), true)), long.String()},
		"long LZW, late":         {"/LZWDecode", "<< /EarlyChange 0 >>", string(lzw(long.String(), false)), long.String()},
		"PNG prediction, up":     {"/FlateDecode", "<< /Predictor 12 /Columns 3 >>", deflate("\x02abc\x02\x01\x01\x01\x00xyz\x01a\x01\x01"), "abcbcdxyzabc"},
		"PNG, average and Paeth": {"/FlateDecode", "<< /Predictor 15 /Columns 2 >>", deflate("\x00ab\x03\x01\x01\x04\x01\x01"), "ab" + string([]byte{'a'/2 + 1, ('a'/2+1+'b')/2 + 1}) + string([]byte{'a'/2 + 2, ('a'/2+1+'b')/2 + 2})},
		"TIFF prediction":        {"/FlateDecode", "<< /Predictor 2 /Columns 3 >>", deflate("a\x01\x01x\x01\x01"), "abcxyz"},
		"a picture":              {"/DCTDecode", "null", "\xff\xd8", ""},
	} {
		if got := read(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%s: %.60q (%d bytes), want %.60q (%d)", what, got, len(got), c[3], len(c[3]))
		}
	}
}

func TestLetters(t *testing.T) {
	font := func(s string) Value {
		r, err := NewReader(file(table(0), append(onePage("x"), s,
			strm("", "%!PS-AdobeFont-1.0: CMR10\n/Encoding 256 array\n0 1 255 {1 index exch /.notdef put} for\ndup 14 /ffi put\ndup 15/bullet put\ndup 300 /a put\n"+
				"dup 88 /summationdisplay put\ndup 48 /prime put\nreadonly def\ndup 65 /B put\ncurrentfile eexec dup 66 /C put"))...))
		if err != nil {
			t.Fatal(err)
		}
		return r.resolve(objptr{5, 0}, 0)
	}
	const tex = "<< /Subtype /Type1 /BaseFont /ABCDEF+CMR10 /FontDescriptor << /FontFile 6 0 R >> "
	for _, c := range []struct {
		font string
		code byte
		want string
	}{
		{"<< /Encoding /WinAnsiEncoding >>", 0x80, "€"},
		{"<< /Encoding /MacRomanEncoding >>", 0x8E, "é"},
		{"<< /Subtype /Type1 >>", 0xAE, "\uFB01"},
		{"<< /Subtype /Type1 >>", '\'', "’"},
		{"<< /Subtype /TrueType >>", 0xE9, "é"},
		{"<< /Subtype /Type1 /BaseFont /ABCDEF+Symbol >>", 'a', "α"},
		{"<< /Encoding << /Differences [65 /Eacute /f_f_i /uni20AC /u1F600 /a.sc] >> >>", 'A', "É"},
		{"<< /Encoding << /Differences [65 /Eacute /f_f_i /uni20AC /u1F600 /a.sc] >> >>", 'B', "ffi"},
		{"<< /Encoding << /Differences [65 /Eacute /f_f_i /uni20AC /u1F600 /a.sc] >> >>", 'C', "€"},
		{"<< /Encoding << /Differences [65 /Eacute /f_f_i /uni20AC /u1F600 /a.sc] >> >>", 'D', "😀"},
		{"<< /Encoding << /Differences [65 /Eacute /f_f_i /uni20AC /u1F600 /a.sc] >> >>", 'E', "a"},
		{tex + ">>", 14, "\uFB03"},
		{tex + ">>", 15, "•"},
		{tex + ">>", 'X', "∑"},
		{tex + ">>", '0', "′"},
		{tex + ">>", 'A', "A"},
		{tex + ">>", 'B', "B"},
		{tex + "/Encoding << /Differences [14 /fi] >> >>", 14, "\uFB01"},
		{tex + "/Encoding /WinAnsiEncoding >>", '0', "0"},
		{"<< /Subtype /Type3 >>", 0xE9, "é"},
		{"<< /Subtype /Type3 /Encoding << /Differences [228 /a228 /c229 97 /a97] >> >>", 0xE4, "ä"},
		{"<< /Subtype /Type3 /Encoding << /Differences [228 /a228 /c229 97 /a97] >> >>", 0xE5, "å"},
		{"<< /Subtype /Type1 /BaseFont /ZapfDingbats >>", '4', "✔"},
		{"<< /Subtype /Type1 /BaseFont /ABCDEF+ZapfDingbats >>", 'l', "●"},
		{"<< /Subtype /Type1 /BaseFont /ZapfDingbats >>", 0xFE, "➾"},
		{"<< /Subtype /Type1 /BaseFont /ZapfDingbats /Encoding << /Differences [65 /a20 /a191] >> >>", 'A', "✔"},
		{"<< /Subtype /Type1 /BaseFont /ZapfDingbats /Encoding << /Differences [65 /a20 /a191] >> >>", 'B', "➾"},
	} {
		if got := Letters(font(c.font))[c.code]; got != c.want {
			t.Errorf("%s, %q: %q, want %q", c.font, c.code, got, c.want)
		}
	}
	for enc, c := range map[string][2]string{"90ms-RKSJ-H": {"\x93\x8c\x8b\x9eA", "東京A"}, "GBK-EUC-H": {"\xb1\xb1\xbe\xa9", "北京"}, "ETen-B5-H": {"\xa5x\xa5_", "台北"}, "KSCms-UHC-H": {"\xbc\xad\xbf\xef", "서울"}, "UniJIS-UTF16-H": {"\x67\x71\xD8\x3D\xDE\x00", "東😀"}} {
		cs := CharsetOf(font("<< /Subtype /Type0 /Encoding /" + enc + " >>"))
		if cs == nil {
			t.Errorf("%s is not known", enc)
			continue
		}
		got := ""
		for s := c[0]; s != ""; {
			n, text, _ := cs.Next(s)
			got, s = got+text, s[n:]
		}
		if got != c[1] {
			t.Errorf("%s: %q, want %q", enc, got, c[1])
		}
	}
}

// A page that is listed twice is there twice in every viewer; left out, all pages after it had the wrong number.
func TestPagesListedTwice(t *testing.T) {
	objs := onePage("x")
	objs[1] = "<< /Type /Pages /Kids [3 0 R 5 0 R 3 0 R 2 0 R 6 0 R 6 0 R] /Count 7 >>"
	objs = append(objs, "<< /Type /Page /Parent 2 0 R /N 1 >>", "<< /Type /Pages /Parent 2 0 R /Kids [5 0 R 6 0 R] /Count 1 >>")
	r, err := NewReader(file(table(0), objs...))
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, p := range r.Pages() {
		got += strconv.Itoa(int(p.V.Key("N").Int64()))
	}
	if got != "01011" {
		t.Errorf("pages %q", got)
	}
}

func TestTextStrings(t *testing.T) {
	for in, want := range map[string]string{"(plain)": "plain", `(a\(b\)\101\r\n(c))`: "a(b)A\r\n(c)", "<FEFF00E9>": "é", "<FFFEE900>": "é", "<EFBBBFC3A9>": "é", "<A0>": "€", "<4 1 4>": "A@", "(a\\\nb)": "ab"} {
		r, err := NewReader(file(table(0), append(onePage("x"), in)...))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.resolve(objptr{5, 0}, 0).Text(); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// Files made to keep a reader busy or to fill its memory.
func TestHostileFilesEnd(t *testing.T) {
	many := strings.Repeat
	kids := func(n int) string { // each level names the next one twice
		var b strings.Builder
		b.WriteString("%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n")
		for i := range n {
			fmt.Fprintf(&b, "%d 0 obj << /Type /Pages /Kids [%d 0 R %d 0 R] >> endobj\n", i+2, i+3, i+3)
		}
		return b.String()
	}
	wide := func(n int, last string) string { // three levels, each naming the next one n times
		s := "%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n"
		for i := range 3 {
			s += fmt.Sprintf("%d 0 obj << /Type /Pages /Kids [%s] >> endobj\n", i+2, many(fmt.Sprintf("%d 0 R ", i+3), n))
		}
		return s + "5 0 obj " + last + " endobj\n"
	}
	for what, s := range map[string]string{
		"arrays in arrays":           "%PDF-1.4\n1 0 obj " + many("[", 2<<20),
		"dictionaries":               "%PDF-1.4\n1 0 obj " + many("<< /A ", 1<<20),
		"brackets in a string":       "%PDF-1.4\n1 0 obj " + many("(", 2<<20),
		"the same pages many times":  kids(3000),
		"a list named many times":    wide(1000, "["+many("0 ", 1000)+"]"),
		"pages named many times":     wide(3000, "<< /Type /Page >>"),
		"an object that is itself":   "%PDF-1.4\n1 0 obj 1 0 R endobj trailer << /Root 1 0 R >>",
		"a length that is itself":    "%PDF-1.4\n1 0 obj << /Length 1 0 R >> stream\nx\nendstream endobj trailer << /Root 1 0 R >>",
		"a stream inside itself":     "%PDF-1.4\n1 0 obj << /Type /ObjStm /N 9 /First 5 /Length 6 0 R >> stream\n6 0 9\nendstream endobj trailer << /Root 6 0 R >>",
		"many small objects":         "%PDF-1.4\n" + many("1 0 obj\n", 500000),
		"many open arrays":           "%PDF-1.4\n" + many("1 0 obj [\n", 300000),
		"many open dictionaries":     "%PDF-1.4\n" + many("1 0 obj << /A\n", 300000),
		"many streams without end":   "%PDF-1.4\n" + many("1 0 obj<<>>stream\n", 20000),
		"an index of a huge count":   "%PDF-1.4\nxref\n0 4000000000\n trailer << /Root 1 0 R >>\nstartxref\n9\n",
		"an index that names itself": "%PDF-1.4\nxref\n0 0\ntrailer << /Root 1 0 R /Prev 9 >>\nstartxref\n9\n",
		"a huge number":              "%PDF-1.4\n1 0 obj " + many("9", 1<<20) + " endobj",
	} {
		start := time.Now()
		if r, err := NewReader([]byte(s)); err == nil {
			for _, p := range r.Pages() {
				_, _ = io.ReadAll(Contents(p.V.Key("Contents")))
			}
		}
		if d := time.Since(start); d > 8*time.Second {
			t.Errorf("%s took %s", what, d)
		} else {
			t.Logf("%s: %s", what, d)
		}
	}
}

func FuzzReader(f *testing.F) {
	f.Add(file(table(0), onePage("(Rent is due) Tj")...))
	for _, n := range []string{"rc4-40", "aes-128", "aes-256"} {
		b, _ := os.ReadFile("testdata/" + n + ".pdf")
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := NewReader(data)
		if err != nil {
			return
		}
		for i, p := range r.Pages() {
			if i > 20 {
				break
			}
			Interpret(io.LimitReader(Contents(p.V.Key("Contents")), 1<<20), func(stk *Stack, _ string) {
				for stk.Len() > 0 {
					stk.Pop()
				}
			})
			fonts := p.Resources().Key("Font")
			Letters(fonts.Key("F1"))
			if letters := CIDLetters(fonts.Key("F1")); letters != nil {
				for _, cid := range []int{-1, 0x41, 1 << 62, math.MaxInt} {
					letters(cid)
				}
			}
			if cs := CharsetOf(fonts.Key("F1")); cs != nil {
				for s := "\x81\x40\x00A\xff"; s != ""; {
					n, _, _ := cs.Next(s)
					s = s[n:]
				}
			}
		}
	})
}

// A font program that is broken in any way gives the letters it can, or none: it never stops the reader.
func FuzzTrueTypeLetters(f *testing.F) {
	table := func(cmap ...byte) []byte { // a font with this "cmap" table only
		return append([]byte("\x00\x01\x00\x00\x00\x01\x00\x10\x00\x00\x00\x00cmap\x00\x00\x00\x00\x00\x00\x00\x1c\x00\x00\x00\x00"), cmap...)
	}
	f.Add(table(0, 0, 0, 1, 0, 3, 0, 1, 0, 0, 0, 12, // Windows, the first 65,536 letters: A is glyph 5, B and C by a list
		0, 4, 0, 44, 0, 0, 0, 6, 0, 0, 0, 0, 0, 0,
		0, 'A', 0, 'C', 0xFF, 0xFF, 0, 0, 0, 'A', 0, 'B', 0xFF, 0xFF, 0xFF, 0xC4, 0, 0, 0, 1, 0, 0, 0, 4, 0, 0, 0, 7, 0, 8))
	f.Add(table(0, 0, 0, 1, 0, 3, 0, 10, 0, 0, 0, 12, // all of Unicode, with a group that claims every letter
		0, 12, 0, 0, 0, 0, 0, 28, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 1))
	f.Fuzz(func(t *testing.T, data []byte) {
		for glyph, r := range trueTypeLetters(data) {
			if glyph <= 0 || glyph > 0xFFFF || !utf8.ValidRune(r) {
				t.Fatalf("glyph %d is %U", glyph, r)
			}
		}
	})
}

func TestTrueTypeLetterRank(t *testing.T) {
	// The radical and the ideograph of the same shape share a glyph: the text is the ideograph.
	if letterRank('日') >= letterRank('⽇') || letterRank('⽇') >= letterRank('\uE000') {
		t.Error("an ideograph comes before its radical, and both before a private letter")
	}
}
