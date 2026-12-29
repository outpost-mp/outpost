package main

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func TestArchiveSearchInAFolderThatIsNotThere(t *testing.T) {
	data := testZip(map[string]string{"src/a.txt": "hello"})
	for _, search := range []string{"", "hello"} {
		if got := readArchive("x.zip", data, "scr", search, 0, 0, 1<<20); !strings.Contains(got, "no file or folder scr") {
			t.Errorf("search %q: %q", search, got)
		}
	}
}

// The limit on what a model is given counts characters, so other alphabets get as much as Latin.
func TestPassagesCountCharacters(t *testing.T) {
	text := strings.Repeat("привет ", 100) // 700 characters, 1,300 bytes
	hit := hitView{StashHit: StashHit{Text: text, Fused: 1, Cos: 1}, ResName: "a.txt"}
	if given, _ := passagesFor([]hitView{hit, hit}, 5, 1500, nil); len(given) != 2 {
		t.Fatalf("%d passages of 700 characters fit into 1,500", len(given))
	}
}

func TestSourcesCitedTogether(t *testing.T) {
	f := &stashFound{sources: []StashSource{{N: 1}, {N: 2}, {N: 3}}}
	for text, want := range map[string]int{"So it is [1, 3].": 2, "See [2;3] and [1].": 3, "Only [2].": 1, "Nothing named.": 3} {
		m := ChatMsg{Text: text}
		f.apply(&m)
		if len(m.Sources) != want {
			t.Errorf("%q: %v", text, m.Sources)
		}
	}
}

func TestPlainTextKeepsWhatFollowsAnOpenTitleCode(t *testing.T) {
	for in, want := range map[string]string{
		"a \x1b]8;; and the rest\nof the answer":     "a 8;; and the rest\nof the answer",
		"a \x1b]0;title\x07b \x1b[1mc\x1b[0m":        "a b c",
		"a \x1b]8;;http://x\x1b\\b":                  "a b",
		"first \x1b] line\nsecond \x1b[1mbold\x1b[m": "first  line\nsecond bold",
	} {
		if got := plainText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestCSVWithATitleLine(t *testing.T) {
	for in, sep := range map[string]byte{
		"Sales in May\nName;Price\nApple;1,50\nPear;2,30\n": ';',
		"Stock\nname\tcount\napple\t1\n":                    '\t',
		"Report\na,b\n1,2\n":                                ',',
		"Name\nSmith; John\n":                               ',', // one line says too little
	} {
		if got, _ := csvSepOf("t.csv", []byte(in)); got != sep {
			t.Errorf("%q: %q, want %q", in, got, sep)
		}
	}
}

// The check for lost text reads the same main part as the reader: Word for the web calls it document2.xml.
func TestLostTextCheckReadsTheNamedMainPart(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, text := range map[string]string{
		"_rels/.rels":        `<Relationships><Relationship Id="r1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document2.xml"/></Relationships>`,
		"word/document2.xml": `<w:document ` + wNS + `><w:body>` + wPara("Kept text") + `</w:body></w:document>`,
	} {
		w, _ := z.Create(name)
		_, _ = w.Write([]byte(text))
	}
	_ = z.Close()
	lines, _, err := docxLines(b.Bytes())
	if err != nil || len(lines) != 1 || lines[0].text != "Kept text" {
		t.Fatalf("%+v %v", lines, err)
	}
}
