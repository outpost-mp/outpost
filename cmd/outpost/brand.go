package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The instance name and accent colour (docs/roadmap/instance-name-accent.md): an admin can name this controller and
// pick one of a few preset accents, so people running more than one Outpost can tell their tabs apart. Both are
// blank by default (the page says "Outpost" in the usual blue). Presets only, no free colour: each has a light and a
// dark value in web/style.css that was checked for readable text.

const maxInstanceName = 30

// instanceAccents are the preset ids the page knows (web/style.css [data-accent=...]); "" is the default blue.
var instanceAccents = map[string]bool{"teal": true, "green": true, "purple": true, "orange": true, "rose": true}

// cleanInstanceName trims, drops control characters and keeps at most 30 characters.
func cleanInstanceName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	s = strings.TrimSpace(s)
	for utf8.RuneCountInString(s) > maxInstanceName {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return strings.TrimSpace(s)
}

// cleanInstanceAccent returns a known preset id, or "" for the default (and for anything unknown).
func cleanInstanceAccent(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if instanceAccents[s] {
		return s
	}
	return ""
}

// brandView is what every signed-in page reads (in /api/me): the name and accent, both possibly blank.
func (c *Controller) brandView() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]string{"name": c.settings.InstanceName, "accent": c.settings.InstanceAccent}
}
