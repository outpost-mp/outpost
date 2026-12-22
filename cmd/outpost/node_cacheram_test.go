package main

import (
	"strings"
	"testing"
)

func TestCacheRAMLimit(t *testing.T) {
	for ram, want := range map[uint64]int{
		0:         0, // unknown: llama-server's default
		8 << 30:   512,
		16 << 30:  1024,
		64 << 30:  4096,
		128 << 30: 0, // the default is no more than its share
		512 << 30: 0,
	} {
		if got := cacheRAMLimit(ram); got != want {
			t.Errorf("%d GB: %d, want %d", ram>>30, got, want)
		}
	}
}

func TestCacheRAMArgs(t *testing.T) {
	n := &Node{moeHelp: map[string]bool{"new\x00" + cacheRAMFlag: true, "old\x00" + cacheRAMFlag: false}}
	join := func(server string, ram uint64, extra ...string) string {
		return strings.Join(n.cacheRAMArgs(server, extra, ram), " ")
	}
	if got := join("new", 8<<30); got != "--cache-ram 512" {
		t.Errorf("8 GB: %q", got)
	}
	for _, extra := range []string{"-cram", "--cache-ram", "--cache-ram=0"} {
		if got := join("new", 8<<30, extra); got != "" {
			t.Errorf("the person's own %s: added %q", extra, got)
		}
	}
	if got := join("old", 8<<30); got != "" {
		t.Errorf("a build without the flag: %q", got)
	}
	if got := join("new", 256<<30); got != "" {
		t.Errorf("256 GB: %q", got)
	}
}
