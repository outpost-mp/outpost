package main

// Text in any language: searching it, cutting it, naming files with it, and reading files written in an older encoding.
//
// Three things about text are easy to forget when all of one's own is English. A character is one to four bytes, and what a
// person sees as one letter can be several characters. The same word can be stored in two ways: a Mac names a file with
// "e" and a separate accent where other systems use one "é", and takes a Korean syllable apart into its letters. And
// Chinese, Japanese and Thai have no spaces between words, so splitting on spaces finds none.

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// ---- comparing ----

// foldTableEnd is where foldTable stops: Latin, Greek, Cyrillic, Hebrew, Arabic, Indic, Thai and their extensions are below it.
const foldTableEnd = 0x2000

// foldTable is what each character below foldTableEnd counts as in a search: 0 for an accent or vowel mark that is
// left out, foldMany for one that becomes several (foldMore has them), otherwise one character.
var foldTable = sync.OnceValue(func() *[foldTableEnd]rune {
	var t [foldTableEnd]rune
	for r := range rune(foldTableEnd) {
		t[r] = foldSlow(r)
	}
	return &t
})

const foldMany = -1

// foldDropped says whether a mark is left out of searches: Latin, Greek and Cyrillic accents, Hebrew points, and Arabic
// vowel signs and the stretching line. The vowel signs of Hindi, Thai and the like are letters of the word and stay.
func foldDropped(r rune) bool {
	switch {
	case r >= 0x300 && r <= 0x36F, r >= 0x591 && r <= 0x5C7 && unicode.Is(unicode.Mn, r),
		r >= 0x610 && r <= 0x61A, r >= 0x64B && r <= 0x65F, r == 0x670, r == 0x640:
		return true
	case r == 0xAD, r >= 0x200B && r <= 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2060 && r <= 0x2069, r == 0xFEFF, r >= 0xFE00 && r <= 0xFE0F:
		return true // no width of their own: soft hyphens, joiners, direction marks, variation selectors
	}
	return false
}

func foldString(r rune) string {
	if r == 'ı' {
		return "i"
	}
	r = unicode.ToLower(r)
	if r == 'ς' { // the form of σ at the end of a word
		r = 'σ'
	}
	return norm.NFKC.String(strings.Map(func(d rune) rune {
		if foldDropped(d) {
			return -1
		}
		return unicode.ToLower(d)
	}, norm.NFKD.String(string(r))))
}

func foldSlow(r rune) rune {
	s := foldString(r)
	if s == "" {
		return 0
	}
	if one, n := utf8.DecodeRuneInString(s); n == len(s) {
		return one
	}
	return foldMany
}

// foldRune appends what r counts as in a search.
func foldRune(b []byte, r rune) []byte {
	f := r
	switch {
	case r < 0x80:
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		return append(b, byte(r))
	case r < foldTableEnd:
		f = foldTable()[r]
	case r >= 0x3041 && r <= 0x3096, r >= 0x30A1 && r <= 0x30FA, r >= 0x3400 && r <= 0x9FFF, r >= 0xAC00 && r <= 0xD7A3:
		return utf8.AppendRune(b, r) // the letters of Chinese, Japanese and Korean have no case
	default:
		f = foldSlow(r)
	}
	switch f {
	case 0:
		return b
	case foldMany:
		return append(b, foldString(r)...)
	}
	return utf8.AppendRune(b, f)
}

// foldText is s as searches compare it: small letters, without accents and vowel points, and the same whichever way its
// letters are stored. Text and query both go through it.
func foldText(s string) string {
	plain, small := true, true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x80 {
			plain = false
			break
		} else if c >= 'A' && c <= 'Z' {
			small = false
		}
	}
	if plain {
		if small {
			return s
		}
		return strings.ToLower(s)
	}
	b := make([]byte, 0, len(s))
	for _, r := range norm.NFC.String(s) {
		b = foldRune(b, r)
	}
	return string(b)
}

// foldAt finds, in the text whose folded form was searched, the place of byte at of the folded form.
// text must be in the form norm.NFC gives.
func foldAt(text string, at int) int {
	var b [64]byte
	n := 0
	for i, r := range text {
		if n >= at && !foldDropped(r) {
			return i
		}
		n += len(foldRune(b[:0], r))
	}
	return len(text)
}

// ---- words ----

// gramLen is how many characters stand for a word in a script that has no spaces between words, or, in Korean, one that
// joins endings to its words; 0 for scripts with words of their own.
func gramLen(r rune) int {
	switch {
	case r < 0x0E00:
		return 0
	case r >= 0x3041 && r <= 0x30FF, r >= 0x31F0 && r <= 0x31FF, // Hiragana and Katakana
		r >= 0x3400 && r <= 0x9FFF, r >= 0xF900 && r <= 0xFAFF, r >= 0x20000 && r <= 0x3FFFF, r == 0x3005, // Chinese characters
		r >= 0xAC00 && r <= 0xD7A3: // Hangul
		return 2
	case r <= 0x0EFF, r >= 0x1000 && r <= 0x109F, r >= 0x1780 && r <= 0x17FF, r >= 0xA9E0 && r <= 0xA9FF, r >= 0xAA60 && r <= 0xAA7F: // Thai, Lao, Burmese, Khmer
		return 3
	}
	return 0
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.M, r)
}

// textWord is a word of a text, or a piece that stands for one in a script without spaces.
type textWord struct {
	text  string
	piece bool // one of several overlapping pieces: a longer word makes more of them
}

// splitWords splits a text into the words a search compares, folded. A run of Chinese, Japanese, Korean or Thai gives every
// pair (Thai: every three) of its neighbouring characters, which is how search engines find words in it without a dictionary.
func splitWords(s string, add func(textWord)) {
	s = foldText(s)
	for s != "" {
		start := strings.IndexFunc(s, isWordRune)
		if start < 0 {
			return
		}
		s = s[start:]
		first, _ := utf8.DecodeRuneInString(s)
		n := gramLen(first)
		end := strings.IndexFunc(s, func(r rune) bool { return !isWordRune(r) || gramLen(r) != n })
		if end < 0 {
			end = len(s)
		}
		run := s[:end]
		s = s[end:]
		if n == 0 {
			add(textWord{text: run})
			continue
		}
		var at []int // where each character begins
		for i := range run {
			at = append(at, i)
		}
		at = append(at, len(run))
		if len(at)-1 <= n {
			add(textWord{text: run, piece: true})
			continue
		}
		for i := 0; i+n < len(at); i++ {
			add(textWord{text: run[at[i]:at[i+n]], piece: true})
		}
	}
}

// commonPieces are pairs that turn up in most questions and say nothing about what is asked.
var commonPieces = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`什么 甚麼 什麼 怎么 怎麼 么时 麼時 时候 時候 如何 哪些 哪个 哪個 多少 可以 我们 我們 你们 你們 他们 他們 这个 這個 那个 那個 是否 为什 為什 没有 沒有 不是 就是
		언제 무엇 어떻 떻게 어디 누구 인가 니다 습니 합니 입니 나요 까요 해요 하는 에서 으로`) {
		m[w] = true
	}
	return m
}()

// tellsNothing says whether a piece is one of those, or Japanese endings and particles, which are written in Hiragana alone.
func tellsNothing(w string) bool {
	return commonPieces[w] || strings.IndexFunc(w, func(r rune) bool { return r < 0x3041 || r > 0x309F }) < 0
}

// ---- cutting ----

// clipRunes cuts s to at most n characters. What a person sees as one letter stays whole: a base and its accents, a family
// emoji, a flag.
func clipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for i := range s {
		if n == 0 {
			return s[:wholeLetter(s, i)]
		}
		n--
	}
	return s
}

// clipBytes cuts s to at most n bytes in the same way.
func clipBytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	return s[:wholeLetter(s, cutRune(s, n))]
}

// wholeLetter moves a cut at byte i of s back to where the letter it falls in begins. i is at the start of a character.
func wholeLetter(s string, i int) int {
	if i >= len(s) {
		return i
	}
	const farthest = 64 // a real letter is shorter; beyond that the text is made of marks and the cut stays
	for at := i; at > 0 && i-at < farthest; {
		next, _ := utf8.DecodeRuneInString(s[at:])
		prev, size := utf8.DecodeLastRuneInString(s[:at])
		switch {
		case unicode.Is(unicode.M, next), next == 0x200D, prev == 0x200D, next >= 0x1F3FB && next <= 0x1F3FF, next >= 0xE0020 && next <= 0xE007F:
			at -= size
			continue
		case isFlagHalf(next) && isFlagHalf(prev):
			halves := 0
			for j := at; j > 0 && halves < 32; halves++ {
				r, n := utf8.DecodeLastRuneInString(s[:j])
				if !isFlagHalf(r) {
					break
				}
				j -= n
			}
			if halves%2 == 1 {
				at -= size
			}
		}
		if at == 0 {
			return i
		}
		return at
	}
	return i
}

func isFlagHalf(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// clipEnd keeps the last n bytes of s, less a character cut in half.
func clipEnd[T string | []byte](s T, n int) T {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for i := 0; i < utf8.UTFMax && i < len(s); i++ {
		if utf8.RuneStart(s[i]) {
			return s[i:]
		}
	}
	if len(s) < utf8.UTFMax {
		return s[len(s):]
	}
	return s
}

// halfRune is how many bytes at the end of b are the start of a character whose rest is still to come.
func halfRune(b []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(b); n++ {
		if c := b[len(b)-n]; utf8.RuneStart(c) {
			if c >= 0xC0 && !utf8.FullRune(b[len(b)-n:]) {
				return n
			}
			return 0
		}
	}
	return 0
}

// countWords counts words for the "1,200 words" beside a document. Text without spaces counts two characters as a word.
func countWords(s string) int {
	n, packed := 0, 0
	in := false
	for _, r := range s {
		if gramLen(r) > 0 && (r < 0xAC00 || r > 0xD7A3) { // Korean has spaces
			packed, in = packed+1, false
			continue
		}
		if unicode.IsSpace(r) {
			in = false
		} else if !in {
			if packed == 0 || isWordRune(r) { // not the punctuation between two such sentences
				n, in = n+1, true
			}
		}
	}
	return n + (packed+1)/2
}

// ---- file names ----

// maxFileName is the longest file name Outpost stores, in bytes. Linux allows 255, and some room is kept for what is added
// to a name (".txt", a number, the marks of a file being written). Windows and macOS count characters, so a name of 90
// Chinese characters is fine there and too long here.
const maxFileName = 200

// fitFileName shortens a file name that Linux could not store, keeping its extension. A few characters made from the whole
// name keep two long names that begin alike apart.
func fitFileName(name string) string {
	if len(name) <= maxFileName {
		return name
	}
	ext := path.Ext(name)
	if len(ext) > 20 {
		ext = ""
	}
	sum := sha256.Sum256([]byte(name))
	mark := "~" + hex.EncodeToString(sum[:3])
	return strings.TrimRight(clipBytes(strings.TrimSuffix(name, ext), maxFileName-len(ext)-len(mark)), " .") + mark + ext
}

// tidyFileName is the name an uploaded file is kept under: in the one form that every system but the Mac writes, so that
// a file sent from a Mac and one sent from a PC are the same file, and short enough to store.
func tidyFileName(name string) string {
	return fitFileName(norm.NFC.String(strings.ToValidUTF8(name, "_")))
}

// tidyPath is tidyFileName for each part of a slash path.
func tidyPath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = tidyFileName(s)
	}
	return strings.Join(parts, "/")
}

// titleFileName makes a file name from a title in any language: letters and digits stay, everything between them becomes
// one dash. "" when nothing is left.
func titleFileName(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(norm.NFC.String(title)) {
		if !isWordRune(r) || r >= 0xFE00 && r <= 0xFE0F || r == 0x20E3 { // the last two: what is left of an emoji
			dash = b.Len() > 0
			continue
		}
		if dash {
			b.WriteByte('-')
			dash = false
		}
		b.WriteRune(r)
	}
	return strings.TrimRight(clipBytes(clipRunes(b.String(), 60), maxFileName-40), "-")
}

// setDownload makes the browser save the reply as a file of that name. A header may hold ASCII only, so a name in another
// script goes along encoded (RFC 6266), with a plain one beside it for programs that do not know that form.
func setDownload(w http.ResponseWriter, name string) {
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' || r == utf8.RuneError || r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 {
			return -1 // also the marks that turn text around: they can make "exe.txt" of a program's name
		}
		return r
	}, name)
	plain := true
	ascii := strings.Map(func(r rune) rune {
		if r >= 0x80 || r == '"' || r == '%' {
			plain = false
			return '_'
		}
		return r
	}, name)
	if ext := path.Ext(ascii); strings.Trim(strings.TrimSuffix(ascii, ext), "_-. ") == "" {
		ascii = "download" + ext // for a program too old to read the real name
	}
	v := `attachment; filename="` + ascii + `"`
	if !plain {
		v += "; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
	}
	w.Header().Set("Content-Disposition", v)
}
