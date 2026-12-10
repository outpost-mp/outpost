package main

import (
	"strings"
	"testing"
)

func TestCleanInstanceName(t *testing.T) {
	long := strings.Repeat("é", 40)
	for in, want := range map[string]string{"  Home lab ": "Home lab", "a\nb\x00c": "abc", "": "", long: strings.Repeat("é", 30)} {
		if got := cleanInstanceName(in); got != want {
			t.Errorf("cleanInstanceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanInstanceAccent(t *testing.T) {
	for in, want := range map[string]string{"Teal": "teal", " orange ": "orange", "blue": "", "#ff0000": "", "": ""} {
		if got := cleanInstanceAccent(in); got != want {
			t.Errorf("cleanInstanceAccent(%q) = %q, want %q", in, got, want)
		}
	}
}
