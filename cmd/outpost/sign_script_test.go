package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The signing script publishes a draft only when its files, the zip included, are the ones the build job made. It
// runs here against a stand-in for gh whose "release" is a folder.
func TestSignScriptRefusesSwappedFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the script runs on GitHub's Linux runners")
	}
	script, err := os.ReadFile("../../.github/sign-outpost-release.sh")
	if err != nil {
		t.Skip("no workflow scripts next to the tests")
	}
	const swapLate = "a zip swapped while it is published"
	const gh = `#!/bin/sh
for a in "$@"; do last=$a; done
case "$*" in
*"-F draft=false"*) echo published > "$REL.state"; [ -z "$SWAP" ] || echo other > "$REL/outpost-1.2.3.zip" ;;
*"[.draft,"*) printf 'true\tv1.2.3\tabc\n' ;;
*endswith*zip*not*) for f in "$REL"/*; do n=${f##*/}; case $n in *.zip|SHA*) ;; *) printf '%s\t%s\n' "$n" "$n" ;; esac; done ;;
*endswith*zip*) for f in "$REL"/*.zip; do [ -e "$f" ] && echo "${f##*/} ${f##*/}"; done ;;
*octet-stream*releases/assets/*) cat "$REL/${last##*/}" ;;
*uploads.github.com*) ;;
esac
exit 0
`
	for _, tc := range []struct {
		name   string
		change func(rel string)
		want   string // in the output when it must refuse
	}{
		{"as built", func(string) {}, ""},
		{"a swapped program", func(rel string) { os.WriteFile(filepath.Join(rel, "outpost-linux-amd64"), []byte("other"), 0o644) }, "do not match"},
		{"a swapped zip", func(rel string) { os.WriteFile(filepath.Join(rel, "outpost-1.2.3.zip"), []byte("other"), 0o644) }, "zip does not match"},
		{"a second zip", func(rel string) { os.WriteFile(filepath.Join(rel, "outpost-1.2.3-new.zip"), []byte("other"), 0o644) }, "zip"},
		{swapLate, func(string) {}, "zip does not match"},
		{"no zip", func(rel string) { os.Remove(filepath.Join(rel, "outpost-1.2.3.zip")) }, "expected only"},
	} {
		dir := t.TempDir()
		rel, bin := filepath.Join(dir, "rel"), filepath.Join(dir, "bin")
		for _, d := range []string{rel, bin} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for p, s := range map[string]string{
			filepath.Join(dir, "sign.sh"):             string(script),
			filepath.Join(dir, "sign-sums.sh"):        "echo sig > \"$1/SHA256SUMS.sig\"\n",
			filepath.Join(bin, "gh"):                  gh,
			filepath.Join(rel, "outpost-linux-amd64"): "program",
			filepath.Join(rel, "catalog.json"):        "{}",
			filepath.Join(rel, "outpost-1.2.3.zip"):   "zip",
		} {
			if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		sums := fmt.Sprintf("%x  outpost-linux-amd64\n%x  catalog.json\n", sha256.Sum256([]byte("program")), sha256.Sum256([]byte("{}")))
		tc.change(rel)
		swap := ""
		if tc.name == swapLate {
			swap = "1"
		}
		cmd := exec.Command("sh", filepath.Join(dir, "sign.sh"), "1.2.3", "7", base64.StdEncoding.EncodeToString([]byte(sums)), fmt.Sprintf("%x", sha256.Sum256([]byte("zip"))))
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "REL="+rel, "SWAP="+swap, "GITHUB_REPOSITORY=o/r", "GITHUB_SHA=abc")
		out, err := cmd.CombinedOutput()
		_, serr := os.Stat(rel + ".state")
		published := serr == nil
		if tc.want == "" && (err != nil || !published) || tc.want != "" && (err == nil || published != (swap != "") || !strings.Contains(string(out), tc.want)) {
			t.Errorf("%s: err %v, published %v\n%s", tc.name, err, published, out)
		}
	}
}
