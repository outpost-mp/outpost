package main

import "testing"

func TestControllerHostFromURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://192.0.2.10:8443": "192.0.2.10",
		"https://example.local":   "example.local",
		"":                        "",
		"::bad":                   "",
	} {
		if got := controllerHostFromURL(in); got != want {
			t.Errorf("controllerHostFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildNotes(t *testing.T) {
	builds := map[string]string{"a": "b6789", "b": "b6789", "c": "b6700"}
	got := buildNotes(builds, "")
	if len(got) != 1 || got["c"] == "" {
		t.Fatalf("majority: %v", got)
	}
	if got := buildNotes(builds, "b6700"); len(got) != 2 || got["c"] != "" {
		t.Fatalf("pinned: %v", got)
	}
	if got := buildNotes(map[string]string{"a": "b1", "b": "b2"}, ""); len(got) != 1 || got["a"] == "" {
		t.Fatalf("tie keeps the newest: %v", got)
	}
	if got := buildNotes(nil, ""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
}
