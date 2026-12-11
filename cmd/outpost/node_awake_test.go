package main

import "testing"

func TestCaffeinateFor(t *testing.T) {
	ps := `    1 /sbin/launchd
  304 /usr/bin/caffeinate -i -w 304
  304 /Library/Application Support/outpost/node/agent/outpost-1.5.2 node
  500 /usr/bin/caffeinate -i -w 500
`
	if !caffeinateFor(ps, 304) {
		t.Fatal("existing caffeinate for 304 not found")
	}
	if caffeinateFor(ps, 305) {
		t.Fatal("found a caffeinate for a pid that has none")
	}
	if caffeinateFor("  304 /usr/bin/caffeinate -i -w 999\n", 304) {
		t.Fatal("a caffeinate watching another pid must not count")
	}
	if caffeinateFor("", 304) {
		t.Fatal("empty listing")
	}
}
