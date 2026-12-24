package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/unicode/norm"
)

// People's text in every language (docs/roadmap/every-language.md): cuts, searches, file names, old encodings.

func TestCutsKeepLettersWhole(t *testing.T) {
	for _, s := range []string{"日本語のテキスト", "नमस्ते दुनिया", "สวัสดีชาวโลก", "e\u0301e\u0301e\u0301", "👩‍👩‍👧‍👦👩‍👩‍👧‍👦", "🇺🇦🇫🇷🇯🇵", "שָׁלוֹם", "👍🏽👍🏽"} {
		whole := map[string]bool{"": true}
		for n := 0; n <= len(s); n++ {
			got := clipBytes(s, n)
			if len(got) > n || !strings.HasPrefix(s, got) || !utf8.ValidString(got) {
				t.Fatalf("clipBytes(%q, %d) = %q", s, n, got)
			}
			if n >= 25 || strings.HasPrefix(s, "🇺🇦") && n >= 8 { // a letter too long for the limit is cut, rather than the text lost
				whole[got] = true
			}
			if end := string(clipEnd([]byte(s), n)); !utf8.ValidString(end) || !strings.HasSuffix(s, end) {
				t.Errorf("clipEnd(%q, %d) = %q", s, n, end)
			}
		}
		if s == "🇺🇦🇫🇷🇯🇵" && len(whole) != 4 {
			t.Errorf("flags cut in half: %v", whole)
		}
		if strings.HasPrefix(s, "👩") && len(whole) != 3 {
			t.Errorf("families cut in half: %v", whole)
		}
	}
	if got := clipRunes("ne\u0301e", 2); got != "n" && got != "n…" {
		t.Errorf("the accent was cut off its letter: %q", got)
	}
	if got := clipBytes(strings.Repeat("\u0301", 200), 101); len(got) < 90 {
		t.Errorf("text of nothing but marks: %d bytes", len(got))
	}
}

func TestFoldText(t *testing.T) {
	for _, same := range [][2]string{
		{"Élève", "e\u0301le\u0300ve"}, {"ZÜRICH", "zurich"}, {"שָׁלוֹם", "שלום"}, {"مُحَمَّد", "محمد"}, {"ΟΔΟΣ", "οδος"}, {"İstanbul", "ISTANBUL"},
		{"ｱｲｳ ＡＢＣ", "アイウ abc"}, {"한국어", norm.NFD.String("한국어")}, {"ガ", norm.NFD.String("ガ")}, {"مـــرحبا", "مرحبا"},
	} {
		if a, b := foldText(same[0]), foldText(same[1]); a != b {
			t.Errorf("%q and %q: %q, %q", same[0], same[1], a, b)
		}
	}
	for _, differ := range [][2]string{{"कि", "की"}, {"ガ", "カ"}, {"ไม", "ไม่"}} { // here the marks are letters
		if foldText(differ[0]) == foldText(differ[1]) {
			t.Errorf("%q and %q count as the same", differ[0], differ[1])
		}
	}
	text := norm.NFC.String("Où est l'École de Zürich?")
	at := strings.Index(foldText(text), "zurich")
	if i := foldAt(text, at); !strings.HasPrefix(text[i:], "Zürich") {
		t.Errorf("found at %q", text[i:])
	}
}

func TestSearchFindsWordsInEveryLanguage(t *testing.T) {
	texts := map[string]string{ // a question's word, and the text that has it
		"网站":       "公司新网站开发项目计划书",
		"契約":       "この契約は来年三月に終了します。",
		"계약은":      "내년 3월에 계약이 만료됩니다",
		"สัญญา":    "กรุณาต่อสัญญาก่อนเดือนมีนาคม",
		"अनुबंध":   "यह अनुबंध मार्च में समाप्त होगा",
		"العقد":    "ينتهي العَقد في مارس",
		"החוזה":    "החוזה מסתיים במרץ",
		"élèves":   "Les e\u0301le\u0300ves de Zürich",
		"договор":  "Договор заканчивается",
		"straße 🎉": "Die Straße 🎉 ist lang",
	}
	for q, text := range texts {
		have := tokenize(text)
		if !slices.ContainsFunc(tokenize(q), func(w string) bool { return slices.Contains(have, w) }) {
			t.Errorf("%q does not find %q: %q in %q", q, text, tokenize(q), have)
		}
		words := recallWords(q)
		if len(words) == 0 || !slices.ContainsFunc(words, func(w string) bool { return strings.Contains(foldText(text), w) }) {
			t.Errorf("a past chat: %q does not find %q: %q", q, text, words)
		}
	}
}

func TestOldEncodings(t *testing.T) {
	enc := func(e encoding.Encoding, s string) string {
		out, err := e.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, tc := range []struct {
		e    encoding.Encoding
		text string
	}{
		{charmap.Windows1252, "Prénom;Âge\nÉlodie;34\nCafé très cher à Noël\n"},
		{charmap.Windows1250, "Zażółć gęślą jaźń. Łódź, Kraków, Gdańsk. Święta są już blisko.\n"},
		{charmap.Windows1251, "Договор заканчивается в марте следующего года.\n"},
		{charmap.Windows1251, "ДОГОВОР АРЕНДЫ КВАРТИРЫ\n"},
		{charmap.Windows1252, "El contrato termina en marzo del año próximo; María lo renovará mañana.\n"},
		{charmap.Windows1252, "Kontrakten udløber på tirsdag, siger Søren Kærgård.\n"},
		{charmap.Windows1252, "Größe;Übung;Änderung\n3;4;5\n"},
		{charmap.Windows1250, "Smlouva končí v březnu příštího roku a musí být obnovena dříve.\n"},
		{charmap.Windows1254, "Sözleşme önümüzdeki mart ayında sona eriyor, önce yenilenmesi gerekiyor.\n"},
		{charmap.Windows874, "สัญญาจะหมดอายุในเดือนมีนาคมปีหน้าและต้องต่ออายุก่อนหน้านั้น\n"},
		{charmap.CodePage866, "Договор заканчивается в марте следующего года.\n"},
		{charmap.Windows1255, "שם;גיל\nדנה;34\n"},
		{charmap.Windows1256, "الاسم;العمر\nمحمد;34\n"},
		{charmap.KOI8R, "Договор заканчивается в марте следующего года.\n"},
		{charmap.Windows1255, "החוזה מסתיים בחודש מרץ הקרוב ויש לחדש אותו לפני כן.\n"},
		{charmap.Windows1256, "العقد ينتهي في شهر مارس المقبل ويجب تجديده قبل ذلك.\n"},
		{charmap.Windows1253, "Η σύμβαση λήγει τον Μάρτιο και πρέπει να ανανεωθεί.\n"},
		{japanese.ShiftJIS, "契約は来年三月に終了しますので、その前に更新する必要があります。\n"},
		{japanese.EUCJP, "契約は来年三月に終了しますので、その前に更新する必要があります。\n"},
		{simplifiedchinese.GBK, "合同将于明年三月到期，必须在此之前续签。负责人是王小明。\n"},
		{traditionalchinese.Big5, "合約將於明年三月到期，必須在此之前續簽。負責人是王小明，請與他聯絡。\n"},
		{korean.EUCKR, "계약은 내년 3월에 만료되므로 그 전에 갱신해야 합니다.\n"},
	} {
		if got, name, ok := decodeText([]byte(enc(tc.e, tc.text)), ""); !ok || got != tc.text {
			t.Errorf("%v read as %s: %q", tc.e, name, got)
		}
	}
	for name, b := range map[string][]byte{
		"half a character": {0xFF, 0xFE, 'a'}, "zeros": {0xFF, 0xFE, 0, 0, 0, 0}, "a picture": {0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 0, 0, 0, 13}, "a program": []byte("\x7fELF\x02\x01\x01\xe9"),
	} {
		if text, enc, ok := decodeText(b, ""); ok {
			t.Errorf("%s read as %s text: %q", name, enc, text)
		}
	}
	if got, enc, ok := decodeText([]byte{0xFF, 0xFE, 'h', 0, 5, 0, 'i', 0}, ""); ok {
		t.Errorf("control characters: %q %s", got, enc)
	}
	if got, enc, ok := decodeText([]byte{0xFF, 0xFE, 'h', 0, 0xE9, 0x05, '\n', 0}, ""); !ok || got != "hש\n" || enc != "UTF-16" {
		t.Errorf("Windows Notepad's Unicode: %q %s %v", got, enc, ok)
	}
	if got := pageText([]byte(`<meta charset="shift_jis">`+enc(japanese.ShiftJIS, "日本")), "text/html"); !strings.HasSuffix(got, "日本") {
		t.Errorf("a web page: %q", got)
	}
	rtf := `{\rtf1\ansi\ansicpg1251{\fonttbl{\f0\fcharset204 Arial;}}\f0 \'cf\'f0\'e8\'e2\'e5\'f2}`
	if got, err := rtfText([]byte(rtf)); err != nil || strings.TrimSpace(got) != "Привет" {
		t.Errorf("rtf: %q %v", got, err)
	}
	csv := enc(charmap.Windows1252, "Prénom;Âge\nÉlodie;34\n")
	if text, info, err := extractDocument("liste.csv", []byte(csv)); err != nil || !strings.Contains(text, "Élodie") || info.Enc == "" {
		t.Errorf("a spreadsheet saved by Excel: %q %+v %v", text, info, err)
	}
}

func TestOldZipNames(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	want := "契約書のコピー.txt"
	old, _ := japanese.ShiftJIS.NewEncoder().String(want)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: old, NonUTF8: true})
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("x"))
	zw.Close()
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if readZipNames(zr); zr.File[0].Name != want {
		t.Errorf("name: %q", zr.File[0].Name)
	}
}

func TestFileNamesInEveryLanguage(t *testing.T) {
	long := strings.Repeat("超長い名前", 40)
	a, b := tidyFileName(long+"1.txt"), tidyFileName(long+"2.txt")
	if a == b || len(a) > maxFileName || !utf8.ValidString(a) || !strings.HasSuffix(a, ".txt") {
		t.Errorf("long names: %q %q", a, b)
	}
	if got := tidyFileName(a); got != a {
		t.Errorf("a name made to fit changed again: %q", got)
	}
	if got := tidyFileName(norm.NFD.String("élève 한국.txt")); got != "élève 한국.txt" {
		t.Errorf("a name from a Mac: %q", got)
	}
	for title, want := range map[string]string{
		titleFileName("План") + ".zip": `attachment; filename="download.zip"; filename*=UTF-8''%D0%BF%D0%BB%D0%B0%D0%BD.zip`,
		"evil\u202egnp.x":              `attachment; filename="evilgnp.x"`,
		"a\"b\r\nX: y.txt":             `attachment; filename="a_bX: y.txt"; filename*=UTF-8''a%22bX%3A%20y.txt`,
	} {
		w := httptest.NewRecorder()
		if setDownload(w, title); w.Header().Get("Content-Disposition") != want {
			t.Errorf("%q: %s", title, w.Header().Get("Content-Disposition"))
		}
	}
}

func TestNamesAndLabelsInEveryLanguage(t *testing.T) {
	for _, n := range []string{"مستخدم النظام الجديد في الشركة", "田中太郎の長い名前のアカウント二番目", "राजेश कुमार शर्मा", strings.Repeat("你", 40)} {
		if err := validUserName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{strings.Repeat("你", 41), "admin\u200b", "ad\u202emin", ""} {
		if validUserName(n) == nil {
			t.Errorf("%q was accepted", n)
		}
	}
	if !sameName("Élodie", "e\u0301LODIE") || sameName("Elodie", "Élodie") {
		t.Error("sameName")
	}
	if got := normLabels([]string{"Büro", "办公室", "gpu"}); len(got) != 3 || !slices.Contains(got, "办公室") {
		t.Errorf("labels: %q", got)
	}
	if got := cleanChatTitle("合同"); got != "合同" {
		t.Errorf("a title of two characters: %q", got)
	}
}

func TestTailAndTableKeepCharacters(t *testing.T) {
	tb := &tailBuf{}
	tb.Write([]byte("x" + strings.Repeat("語", tailMax/3+10)))
	if s := tb.String(); !utf8.ValidString(s) {
		t.Errorf("the end of the output begins with half a character: %q", s[:6])
	}
	if n := halfRune([]byte("ab\xe8\xaa")); n != 2 {
		t.Errorf("half a character at the end: %d bytes", n)
	}
	if n := halfRune([]byte("ab\xff\xff\xff\xff")) + halfRune([]byte("語")); n != 0 {
		t.Errorf("held back %d bytes that will not be completed", n)
	}
	for _, s := range []string{"公司新网站开发项目计划书", "👩‍💻 dev", "สวัสดีชาวโลก", "plain", strings.Repeat("a", 30)} {
		if got := cliCol(s, 12); columns(got) != 12 {
			t.Errorf("%q takes %d columns", got, columns(got))
		}
	}
}

func TestPromptThatDoesNotFitIsShortened(t *testing.T) {
	refused := errors.New(`request (8000 tokens) exceeds the available context size (4096 tokens), try increasing it`)
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: "Be brief."}}}
	for range 20 {
		spec.Messages = append(spec.Messages, ChatMessage{Role: "user", Content: strings.Repeat("שלום ", 100)}, ChatMessage{Role: "assistant", Content: strings.Repeat("עולם ", 100)})
	}
	spec.Messages = append(spec.Messages, ChatMessage{Role: "user", Content: "ומה עכשיו?"})
	before, tries := chatChars(spec.Messages), 0
	out, err := fitWhenFull(spec, func(s InferenceSpec) (*InferenceOutput, error) {
		if tries++; tries == 1 {
			return nil, refused
		}
		if n := chatChars(s.Messages); n*8000/before > 4096 || s.Messages[0].Content != "Be brief." || s.Messages[len(s.Messages)-1].Content != "ומה עכשיו?" {
			t.Errorf("the second try: %d of %d bytes", n, before)
		}
		return &InferenceOutput{Text: "כן"}, nil
	})
	if err != nil || !out.shortened || tries != 2 {
		t.Errorf("%+v %v after %d tries", out, err, tries)
	}
	tries = 0
	if _, err := fitWhenFull(spec, func(InferenceSpec) (*InferenceOutput, error) { tries++; return nil, refused }); !errors.Is(err, refused) || tries != 2 {
		t.Errorf("a prompt that never fits: %v after %d tries", err, tries)
	}
	tries = 0
	if _, err := fitWhenFull(spec, func(InferenceSpec) (*InferenceOutput, error) { tries++; return nil, errors.New("node went away") }); err == nil || tries != 1 {
		t.Errorf("another error was tried again: %d", tries)
	}
}

func TestPDFLinesInReadingOrder(t *testing.T) {
	for drawn, want := range map[string]string{
		reversed("החוזה מסתיים במרץ"):                    "החוזה מסתיים במרץ",
		".ןכ ינפל .Outpost Ltd-ל 1,250.50 םלשל שיו 15-ב": "ב-15 ויש לשלם 1,250.50 ל-Outpost Ltd. לפני כן.",
		"The word םלוע םולש means hello":                 "The word שלום עולם means hello",
		")4.2 ףיעס יפל( הזוח":                            "חוזה (לפי סעיף 4.2)",
		"Plain English (2026)":                           "Plain English (2026)",
	} {
		if got := facingBrackets(readingOrder(drawn)); got != want {
			t.Errorf("%q:\n got %q\nwant %q", drawn, got, want)
		}
	}
	// Pieces come in any order; their places decide.
	at := func(s string, x float64) pdfRun { return pdfRun{s, x, x + float64(utf8.RuneCountInString(s))*5, 10} }
	if got := pdfLineText([]pdfRun{at(reversed("החוזה"), 100), at("2026", 40), at(reversed("מסתיים"), 65)}); got != "החוזה מסתיים 2026" {
		t.Errorf("pieces: %q", got)
	}
	if got := pdfLineText([]pdfRun{at("שלום לכולם", 0)}); got != "שלום לכולם" {
		t.Errorf("a file that holds the letters in reading order: %q", got)
	}
	if got := plainForms("\uFEB3\uFEFC\uFEE1"); got != "سلام" {
		t.Errorf("shaped letters: %q", got)
	}
}

func TestDamagedUTF8StaysUTF8(t *testing.T) {
	long := strings.Repeat("plain English text. ", 5000)
	for name, tc := range map[string]struct{ in, want string }{
		"cut in a character":    {"这是一个很长的网页内容"[:len("这是一个很长的网页内容")-1], "这是一个很长的网页内"},
		"one bad byte":          {"Договор аренды\xff квартиры", "Договор аренды\uFFFD квартиры"},
		"one letter of Latin-1": {"café est très na\xefve, déjà vu", "café est très na\uFFFDve, déjà vu"},
		"far into the file":     {long + "caf\xe9", long + "café"},
	} {
		if got, enc, ok := decodeText([]byte(tc.in), ""); !ok || got != tc.want {
			t.Errorf("%s, read as %s: %q", name, enc, got[max(0, len(got)-60):])
		}
	}
	if got := pageText([]byte("caf\xe9 latte"), "text/html; charset=utf-8"); got != "caf\uFFFD latte" {
		t.Errorf("a page that says it is UTF-8: %q", got)
	}
	if text, _, err := extractDocument("log.txt", []byte("één\x00twee")); err != nil || !strings.Contains(text, "één") {
		t.Errorf("a zero byte in a log: %q %v", text, err)
	}
}

func TestSnippetOfATextEndingInAJoiner(t *testing.T) {
	for _, s := range []string{"thanks👨\u200d", "thanks 👨\u200d", "\u200d", "thanks\u0301"} {
		low := foldText(s)
		for at := range low {
			if utf8.RuneStart(low[at]) {
				snippetAround(s, at, 1)
			}
		}
		recallSnippet(s, []string{"thanks"})
	}
}

func TestLongChineseQueryIsQuick(t *testing.T) {
	ix := &stashIndex{post: map[string][]posting{}, lens: []int{1}, ps: make([]Passage, 1), avg: 1}
	for i := range 200000 {
		ix.post[string([]rune{rune(0x4E00 + i%20000), rune(0x4E00 + i/20000)})] = []posting{{0, 1}}
	}
	var q strings.Builder
	for i := range 4000 {
		q.WriteRune(rune(0x5E00 + i))
	}
	start := time.Now()
	ix.bm25(q.String())
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
	if _, terms, _ := ix.bm25("一"); len(terms) == 0 && len(ix.holding("一")) == 0 {
		t.Error("one character is not found")
	}
}

func TestRTFTwoByteLetters(t *testing.T) {
	for in, want := range map[string]string{
		`{\rtf1\ansi\ansicpg932{\fonttbl{\f0\fcharset128 MS Mincho;}}\f0 \'95\'5c\'8e\'a6}`:                        "表示",
		`{\rtf1\ansi\ansicpg1251{\fonttbl{\f0\fcharset0 Arial;}{\f1\fcharset204 Arial;}}\f0 caf\'e9 \f1 \'cf\'f0}`: "café Пр",
	} {
		if got, err := rtfText([]byte(in)); err != nil || strings.TrimSpace(got) != want {
			t.Errorf("%q, want %q (%v)", got, want, err)
		}
	}
}

func TestLookAlikeUserNames(t *testing.T) {
	for _, n := range []string{"admin\uFE0F", "admin\u200D", "admin\U000E0061", "admin\u034F", "admin\u3164"} {
		if validUserName(n) == nil {
			t.Errorf("%q was accepted", n)
		}
	}
	for _, n := range []string{"👩‍💻 Dana", "می‌خواهم", "❤️ Sam"} {
		if err := validUserName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
}
