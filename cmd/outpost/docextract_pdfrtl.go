package main

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// A PDF holds the letters of a line where they are drawn, from left to right, and says nothing about the order they are
// read in. Hebrew and Arabic therefore came out backwards. Here a line with such letters is put in the order of its
// places on the page, whatever order the program that made the file wrote it in, and then in the order it is read.

// pdfRun is one piece of a line: its text as it stands from left to right, and where it begins and ends along the line.
type pdfRun struct {
	text       string
	begin, end float64
	height     float64
}

const pdfMaxRuns = 20000 // pieces in one line; a line with more stays as it is

func isRTL(r rune) bool {
	return unicode.In(r, unicode.Hebrew, unicode.Arabic, unicode.Syriac, unicode.Thaana, unicode.Nko) && !unicode.IsDigit(r)
}

func hasRTL(s string) bool { return strings.ContainsFunc(s, isRTL) }

func reversed(s string) string {
	r := []rune(s)
	slices.Reverse(r)
	return string(r)
}

// pdfLineText is a line with right-to-left text in it as it is read.
func pdfLineText(runs []pdfRun) string {
	slices.SortStableFunc(runs, func(a, b pdfRun) int {
		switch {
		case a.begin < b.begin:
			return -1
		case a.begin > b.begin:
			return 1
		}
		return 0
	})
	var b strings.Builder
	space := true // the text so far ends in a space
	for i, r := range runs {
		if i > 0 && !space && !strings.HasPrefix(r.text, " ") {
			h := max(r.height, runs[i-1].height)
			switch gap := r.begin - runs[i-1].end; {
			case gap > 1.5*h:
				b.WriteByte('\t')
			case gap > pdfSpaceGap*h:
				b.WriteByte(' ')
			}
		}
		t := r.text
		if space {
			t = strings.TrimLeft(t, " ")
		}
		if t != "" {
			b.WriteString(t)
			space = strings.HasSuffix(t, " ")
		}
	}
	drawn := b.String()
	read := readingOrder(drawn)
	if endingsFit(read) < endingsFit(drawn) { // the file held the letters in reading order after all
		read = drawn
	}
	return plainForms(facingBrackets(read))
}

// endingsFit tells which way round a text is, by letters that only end a word: the more, the likelier it reads as it is.
func endingsFit(s string) int {
	n := 0
	for w := range strings.FieldsFuncSeq(s, func(r rune) bool { return !isWordRune(r) }) {
		r := []rune(w)
		if len(r) < 2 {
			continue
		}
		if strings.ContainsRune("ךםןףץةى", r[len(r)-1]) {
			n++
		}
		if strings.ContainsRune("ךםןףץةى", r[0]) {
			n--
		}
	}
	return n
}

// plainForms gives letters stored by the shape they take in a word (as old Arabic fonts do) as the letters themselves.
func plainForms(s string) string {
	shaped := func(r rune) bool { return r >= 0xFB1D && r <= 0xFDFF || r >= 0xFE70 && r <= 0xFEFC }
	if !strings.ContainsFunc(s, shaped) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if shaped(r) {
			b.WriteString(norm.NFKC.String(string(r)))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// readingOrder turns a line written down from left to right into the order it is read in.
func readingOrder(drawn string) string {
	s := []rune(drawn)
	right, left := 0, 0
	for _, r := range s {
		if isRTL(r) {
			right++
		} else if unicode.IsLetter(r) {
			left++
		}
	}
	if right >= left {
		return string(rightToLeft(s))
	}
	// A left-to-right line that quotes some words: only the words are turned.
	var out []rune
	for i := 0; i < len(s); {
		if !isRTL(s[i]) {
			out = append(out, s[i])
			i++
			continue
		}
		end := i + 1
		for j := end; j < len(s) && (isRTL(s[j]) || !unicode.IsLetter(s[j])); j++ {
			if isRTL(s[j]) {
				end = j + 1
			}
		}
		out = append(out, rightToLeft(s[i:end])...)
		i = end
	}
	return string(out)
}

// rightToLeft reads s from its right end; words in other letters, and numbers, are read from their left.
func rightToLeft(s []rune) []rune {
	out := make([]rune, 0, len(s))
	end := len(s)
	// The left-to-right pieces, found from the left, then everything added from the right.
	var pieces [][2]int
	for i := 0; i < len(s); {
		if !leftToRight(s[i]) {
			i++
			continue
		}
		start, stop, word := i, i+1, unicode.IsLetter(s[i])
		for j := stop; j < len(s) && !isRTL(s[j]) && s[j] != '\t'; j++ {
			if !leftToRight(s[j]) {
				continue
			}
			// Between numbers only a point, a comma and the like join; after a word, anything does.
			if !word && j > stop && (j > stop+1 || !strings.ContainsRune(".,:/-+", s[stop])) {
				break
			}
			word = word || unicode.IsLetter(s[j])
			stop = j + 1
		}
		if stop < len(s) && unicode.IsDigit(s[stop-1]) && strings.ContainsRune("%°€$£₪", s[stop]) {
			stop++
		}
		if start > 0 && unicode.IsDigit(s[start]) && strings.ContainsRune("€$£₪", s[start-1]) && (len(pieces) == 0 || pieces[len(pieces)-1][1] < start) {
			start--
		}
		pieces = append(pieces, [2]int{start, stop})
		i = stop
	}
	for k := len(pieces) - 1; k >= -1; k-- {
		from := 0
		if k >= 0 {
			from = pieces[k][1]
		}
		for i := end - 1; i >= from; i-- {
			out = append(out, s[i])
		}
		if k >= 0 {
			out = append(out, s[pieces[k][0]:pieces[k][1]]...)
			end = pieces[k][0]
		}
	}
	return out
}

func leftToRight(r rune) bool { return unicode.IsDigit(r) || unicode.IsLetter(r) && !isRTL(r) }

// facingBrackets turns the brackets of a line round where they stand back to back, )like this(. A bracket is drawn the
// other way round in right-to-left text; some programs store the one that is meant and others the one that is drawn.
func facingBrackets(s string) string {
	for _, p := range []string{"()", "[]", "{}", "«»"} {
		open, shut := []rune(p)[0], []rune(p)[1]
		if first := strings.IndexRune(s, shut); first < 0 || !strings.ContainsRune(s[first:], open) || strings.ContainsRune(s[:first], open) {
			continue
		}
		s = strings.Map(func(r rune) rune {
			switch r {
			case open:
				return shut
			case shut:
				return open
			}
			return r
		}, s)
	}
	return s
}
