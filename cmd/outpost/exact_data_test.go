package main

import (
	"regexp"
	"strings"
	"testing"
)

// A model that gives up on exact data ("can't generate an EDID hex string from scratch") should
// bring up the Run code card; refusals about things a program cannot make should not.
func TestExactDataRefusalPhrases(t *testing.T) {
	re := regexp.MustCompile(`(?i)` + exactDataRefusal)
	for _, s := range []string{
		"I'm sorry, but I can't generate an EDID hex string from scratch.",
		"I cannot compute the SHA-256 of that file myself.",
		"I am unable to reliably calculate a CRC32 checksum by hand.",
		"I can't produce the exact bytes for that binary file.",
		"I'm not able to generate a valid base64 string here.",
	} {
		if !re.MatchString(s) {
			t.Errorf("should match: %q", s)
		}
	}
	for _, s := range []string{
		"I can't generate images.",
		"I can't create a poem in that style.",
		"I can't build a website from scratch.",
		"I cannot browse the internet.",
		"You can generate a hash with sha256sum.",
	} {
		if re.MatchString(s) {
			t.Errorf("should not match: %q", s)
		}
	}
	// The Run code offer carries it, so one click turns the tool on.
	d := offerDefFor("run_code")
	if d == nil || !d.phrases.MatchString("I can't generate an EDID hex string from scratch.") {
		t.Fatal("run_code offer does not catch an exact-data refusal")
	}
}

// The base prompt and the run_code text steer exact work to a program instead of a refusal.
func TestExactDataPrompts(t *testing.T) {
	base := chatBase()
	for _, want := range []string{"Exact data", "Never refuse", "Run code"} {
		if !strings.Contains(base, want) {
			t.Errorf("chat base prompt lacks %q", want)
		}
	}
	for _, want := range []string{"hex dumps", "checksums", "EDID", "Never say you cannot generate"} {
		if !strings.Contains(chatRunSystem, want) {
			t.Errorf("chatRunSystem lacks %q", want)
		}
	}
	tool, ok := (&codeRunner{stub: func(string, string) (*ExecOutput, map[string][]byte, error) { return nil, nil, nil }}).tool()
	if !ok || !strings.Contains(tool.Description, "exact data") {
		t.Errorf("run_code description lacks exact data: %q", tool.Description)
	}
}
