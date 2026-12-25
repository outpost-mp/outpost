package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A long page is cut at an empty line, else at a line, else at a space, always in the second half, and nothing of it is lost.
func TestPartsOfALongPage(t *testing.T) {
	cut := func(text string, size int) (out []string) {
		at := 0
		for _, p := range pageParts(text, size) {
			if p.from != at || p.to <= p.from {
				t.Fatalf("a part from %d to %d after %d", p.from, p.to, at)
			}
			out, at = append(out, text[p.from:p.to]), p.to
		}
		if at != len(text) {
			t.Fatalf("%d of %d bytes in parts", at, len(text))
		}
		return out
	}
	for _, c := range []struct {
		text string
		size int
		want []string
	}{
		{"0123456789", 10, []string{"0123456789"}},
		{"0123456789a", 10, []string{"0123456789", "a"}},
		{"012345\n\n8 0123", 10, []string{"012345\n\n", "8 0123"}},
		{"01234\n\n\n8 0123", 10, []string{"01234\n\n\n", "8 0123"}},
		{"0123456\n8 0123", 10, []string{"0123456\n", "8 0123"}},
		{"0123456 890123", 10, []string{"0123456 ", "890123"}},
		{"01 3456789abc", 10, []string{"01 3456789", "abc"}}, // a space in the first half would leave a scrap
		{"éééééé", 5, []string{"éé", "éé", "éé"}},
	} {
		if got := cut(c.text, c.size); !slices.Equal(got, c.want) {
			t.Errorf("%q in %d: %q, want %q", c.text, c.size, got, c.want)
		}
	}
}

// Of a long page the model gets the parts with the rarest words of its question, in order, within the room.
func TestWhichPartsOfAPageMatch(t *testing.T) {
	part := func(s string) string { return s + strings.Repeat(".", 99-len(s)) + "\n" }
	text := part("Opening words about the museum") + part("The museum has toilets and lockers") + part("Tickets cost nine euros") + part("The museum shop") + part("Dogs stay outside")
	size := len(part("Opening words about the museum"))
	found := func(ask string, room int) string {
		var out []string
		for _, p := range matchingParts(text, ask, size, room) {
			s := strings.ReplaceAll(text[p.from:p.to], ".", "")
			out = append(out, strings.ReplaceAll(strings.TrimSpace(s), "\n", "/"))
		}
		return strings.Join(out, " | ")
	}
	for _, c := range []struct {
		ask  string
		room int
		want string
	}{
		{"Where are the toilets?", 1000, "The museum has toilets and lockers"},
		{"Is there a toilet?", 1000, "The museum has toilets and lockers"},
		{"ticket and toilet", 1000, "The museum has toilets and lockers/Tickets cost nine euros"}, // neighbours become one
		{"dogs and lockers", 1000, "The museum has toilets and lockers | Dogs stay outside"},
		{"dogs and lockers", size + 10, "The museum has toilets and lockers"},
		{"dogs", 20, ""},
		{"zebras", 1000, ""},
		{"where is it", 1000, ""},
	} {
		got := found(c.ask, c.room)
		if c.room == size+10 { // equally good: either one, but only one
			if strings.Contains(got, " | ") || got == "" {
				t.Errorf("%q in a small room: %q", c.ask, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%q: %q, want %q", c.ask, got, c.want)
		}
	}
	for in, want := range map[string]string{"toilets": "toilet", "bus": "bus", "glass": "glass", "gas": "gas", "cars": "car", "1980s": "1980s"} {
		if got := wordStem(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// Dates that pages write for machines: the day counts, odd ones and ones from the future do not.
func TestDatesOfPages(t *testing.T) {
	soon, late := chatNow().Add(24*time.Hour), chatNow().Add(96*time.Hour)
	for in, want := range map[string]string{
		"2024-03-05": "2024-03-05", " 2024-03-05T10:00:00+02:00 ": "2024-03-05", "2024/03/05 10:00": "2024-03-05", "20240305": "2024-03-05",
		"Tue, 05 Mar 2024 10:00:00 GMT": "2024-03-05", "Tue, 05 Mar 2024 10:00:00 +0100": "2024-03-05",
		"1990-12-31": "", "1991-01-01": "1991-01-01", "2024-13-05": "", "yesterday": "", "": "",
		soon.Format("2006-01-02"): soon.Format("2006-01-02"), late.Format("2006-01-02"): "",
	} {
		got := ""
		if d := pageDay(in); !d.IsZero() {
			got = d.Format("2006-01-02")
		}
		if got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	meta := func(name, day string) string { return `<meta name="` + name + `" content="` + day + `">` }
	for _, c := range []struct {
		src, day string
		changed  bool
	}{
		{meta("date", "2024-01-01") + meta("pubdate", "2023-01-01"), "2024-01-01", false}, // the first one counts
		{meta("last-modified", "2024-02-02") + meta("datemodified", "2024-03-03") + meta("date", "2024-01-01"), "2024-02-02", true},
		{meta("last-modified", "2023-02-02") + meta("date", "2024-01-01"), "2024-01-01", false},
		{meta("last-modified", "2024-02-02"), "2024-02-02", true},
		{`<meta name="date">` + `<meta content="2024-05-05">` + meta("date", "never"), "", false},
	} {
		at, changed := htmlDate(c.src)
		day := ""
		if !at.IsZero() {
			day = at.Format("2006-01-02")
		}
		if day != c.day || changed != c.changed {
			t.Errorf("%s: %s, changed %v; want %s, %v", c.src, day, changed, c.day, c.changed)
		}
	}
}

// What the model is told of a page that does not fit, that was cut off, or that keeps its rest for subscribers.
func TestLongAndCutOffPagesForTheModel(t *testing.T) {
	filler := strings.Repeat("Plain words that say nothing at all here.\n", 700)
	p := webPage{Text: "The start of it.\n" + filler + "The zeppelin hangar closes at noon.\n" + filler}
	got := p.forModel("When does the zeppelin hangar close?", 0, 6000)
	if !strings.Contains(got, "closes at noon") || !strings.Contains(got, "[The start of the page:]\nThe start of it.") || len(got) > 6300 {
		t.Errorf("%d bytes, with the part %v", len(got), strings.Contains(got, "closes at noon"))
	}
	if i, j := strings.Index(got, "[From character "), strings.Index(got, "[The start of the page:]"); i < 0 || j < i {
		t.Error("the part that matches does not come first with its place")
	}
	if got := p.forModel("The start?", 0, 6000); strings.Contains(got, "The parts that match") {
		t.Error("the start of the page was given twice")
	}
	if got := p.forModel("zeppelin", 100, 6000); strings.Contains(got, "The parts that match") || strings.Contains(got, "The start of it") {
		t.Error("asked to read on, it gave the parts once more")
	}
	short := webPage{Text: "All of it.", Walled: true, Overlong: true}
	if got := short.forModel("x", 0, 6000); !strings.Contains(got, "All of it.") || !strings.Contains(got, paywallNote) || !strings.Contains(got, "goes on after character 10") {
		t.Errorf("a page that was cut off: %q", got)
	}
	var over webPage
	if over.setText(" " + strings.Repeat("x", webPageMaxText) + " "); over.Overlong || len(over.Text) != webPageMaxText {
		t.Error("a page of just the longest length was cut")
	}
	if over.setText(strings.Repeat("x", webPageMaxText+1)); !over.Overlong || len(over.Text) != webPageMaxText {
		t.Error("a page over the longest length was not cut")
	}
}
