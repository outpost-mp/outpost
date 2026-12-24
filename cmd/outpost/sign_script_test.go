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

// The compatible llama.cpp builds are signed with the same key. Their script signs a draft only when its files are
// exactly the archives the upload job of that run put there, each under the name a build of that tag has.
func TestCompatSignScriptSignsOnlyWhatWasBuilt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the script runs on GitHub's Linux runners")
	}
	script, err := os.ReadFile("../../.github/sign-llama-compat.sh")
	if err != nil {
		t.Skip("no workflow scripts next to the tests")
	}
	const swapLate = "an archive swapped while it is published"
	// A stand-in for gh whose release is the folder $REL; $STATE says what the release is.
	const gh = `#!/bin/sh
for a in "$@"; do last=$a; done
case "$*" in
*"--method DELETE"*) rm -f "$REL/${last##*/}" ;;
*"-F draft=true"*) rm -f "$REL.state"; echo unpublished > "$REL.back" ;;
*"-F draft=false"*) case "$*" in *"tag_name=llama-compat-v1.2.0"*) ;; *) echo "published without its tag" >&2; exit 1 ;; esac
  echo published > "$REL.state"; [ -z "$SWAP" ] || echo other > "$REL/llama-v1.2.0-bin-ubuntu22-arm64.tar.gz" ;;
*"[.draft,"*) case "$*" in *releases/7*) ;; *) exit 1 ;; esac
  if [ -e "$REL.state" ]; then printf 'false\tllama-compat-v1.2.0\n'; else printf '%s\tllama-compat-v1.2.0\n' "${DRAFT:-true}"; fi ;;
*'select(.name!='*) for f in "$REL"/*; do n=${f##*/}; case $n in SHA256SUMS*) ;; *) printf '%s\t%s\n' "$n" "$n" ;; esac; done ;;
*'select(.name=='*) for f in "$REL"/SHA256SUMS*; do [ -e "$f" ] && echo "${f##*/}"; done ;;
*octet-stream*releases/assets/*) [ -z "$NODOWNLOAD" ] || exit 1; cat "$REL/${last##*/}" ;;
*uploads.github.com*releases/7/*) for a in "$@"; do case $a in *name=*) n=${a##*name=}; [ ! -e "$REL/$n" ] || { echo "$n exists already" >&2; exit 1; }; cp "$last" "$REL/$n" ;; esac; done ;;
*) echo "unexpected gh call: $*" >&2; exit 1 ;;
esac
exit 0
`
	sumOf := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	const arm, mac = "llama-v1.2.0-bin-ubuntu22-arm64.tar.gz", "llama-v1.2.0-bin-macos-x64-noavx2.tar.gz"
	built := sumOf("arm") + "  " + arm + "\n" + sumOf("mac") + "  " + mac + "\n"
	for _, tc := range []struct {
		name       string
		change     func(rel string)
		args       []string // tag, id, checksums; nil = as the workflow passes them
		draft      string
		want       string // in the output when it must refuse
		nodownload string
	}{
		{name: "as built"},
		{name: "a forced rebuild over signed files", change: func(rel string) {
			os.WriteFile(filepath.Join(rel, "SHA256SUMS"), []byte("old"), 0o644)
			os.WriteFile(filepath.Join(rel, "SHA256SUMS.sig"), []byte("old"), 0o644)
		}},
		{name: "a download that fails", nodownload: "1", want: "could not download"},
		{name: "a swapped archive", change: func(rel string) { os.WriteFile(filepath.Join(rel, arm), []byte("other"), 0o644) }, want: "not the archives this run built"},
		{name: "one more file", change: func(rel string) {
			os.WriteFile(filepath.Join(rel, "llama-v1.2.0-bin-ubuntu-x64.tar.gz"), []byte("x"), 0o644)
		}, want: "not the archives this run built"},
		{name: "a file under another name", change: func(rel string) { os.WriteFile(filepath.Join(rel, "outpost-linux-amd64"), []byte("x"), 0o644) }, want: "not the archives this run built"},
		{name: "a missing archive", change: func(rel string) { os.Remove(filepath.Join(rel, mac)) }, want: "not the archives this run built"},
		{name: swapLate, want: "not the archives this run built"},
		{name: "a release that is published already", draft: "false", want: "is not the draft"},
		{name: "another tag's draft", args: []string{"v1.1.0", "7", base64.StdEncoding.EncodeToString([]byte(built))}, want: "is not the draft"},
		{name: "no checksums from the run", args: []string{"v1.2.0", "7", ""}, want: "no expected checksums"},
		{name: "checksums of an archive of another tag", args: []string{"v1.2.0", "7", base64.StdEncoding.EncodeToString([]byte(sumOf("arm") + "  llama-v1.1.0-bin-ubuntu22-arm64.tar.gz\n"))}, want: "is not an archive of llama.cpp v1.2.0"},
		{name: "checksums of a file that is no archive", args: []string{"v1.2.0", "7", base64.StdEncoding.EncodeToString([]byte(sumOf("arm") + "  outpost-linux-amd64\n"))}, want: "is not an archive of llama.cpp v1.2.0"},
	} {
		dir := t.TempDir()
		rel, bin := filepath.Join(dir, "rel"), filepath.Join(dir, "bin")
		for _, d := range []string{rel, bin} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for p, s := range map[string]string{
			filepath.Join(dir, "sign.sh"):      string(script),
			filepath.Join(dir, "sign-sums.sh"): "echo sig > \"$1/SHA256SUMS.sig\"\n",
			filepath.Join(bin, "gh"):           gh,
			filepath.Join(rel, arm):            "arm",
			filepath.Join(rel, mac):            "mac",
		} {
			if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if tc.change != nil {
			tc.change(rel)
		}
		args := tc.args
		if args == nil {
			args = []string{"v1.2.0", "7", base64.StdEncoding.EncodeToString([]byte(built))}
		}
		swap := ""
		if tc.name == swapLate {
			swap = "1"
		}
		cmd := exec.Command("sh", append([]string{filepath.Join(dir, "sign.sh")}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "REL="+rel, "SWAP="+swap, "DRAFT="+tc.draft, "NODOWNLOAD="+tc.nodownload, "GITHUB_REPOSITORY=o/r")
		out, err := cmd.CombinedOutput()
		_, serr := os.Stat(rel + ".state")
		published := serr == nil
		if tc.want == "" {
			sums, _ := os.ReadFile(filepath.Join(rel, "SHA256SUMS"))
			sig, _ := os.ReadFile(filepath.Join(rel, "SHA256SUMS.sig"))
			if err != nil || !published || string(sig) != "sig\n" || !strings.Contains(string(sums), sumOf("arm")+"  "+arm) || !strings.Contains(string(sums), sumOf("mac")+"  "+mac) || strings.Count(string(sums), "\n") != 2 {
				t.Errorf("%s: err %v, published %v, checksums %q\n%s", tc.name, err, published, sums, out)
			}
			continue
		}
		_, berr := os.Stat(rel + ".back")
		if err == nil || published || (berr == nil) != (swap != "") || !strings.Contains(string(out), tc.want) {
			t.Errorf("%s: err %v, published %v, made a draft again %v\n%s", tc.name, err, published, berr == nil, out)
		}
		if _, e := os.Stat(filepath.Join(rel, "SHA256SUMS.sig")); e == nil && swap == "" {
			t.Errorf("%s: a signature was uploaded", tc.name)
		}
	}
}

// Nothing in the workflows signs a release that exists already: the key only ever signs what the same run built
// and checked. (llama-compat.yml had an input for that, from before the builds were signed.)
func TestNoWorkflowSignsAnExistingRelease(t *testing.T) {
	texts := workflowTexts(t, ".github/workflows")
	text, ok := texts["llama-compat.yml"]
	if !ok {
		t.Skip("no workflows next to the tests")
	}
	if strings.Contains(text, "sign_only") || strings.Contains(text, "sign-release-assets") {
		t.Error("llama-compat.yml can sign the files of a release it did not build")
	}
	if _, err := os.Stat("../../.github/sign-release-assets.sh"); err == nil {
		t.Error(".github/sign-release-assets.sh signs whatever a release holds; it must stay removed")
	}
	for name, other := range texts {
		if strings.Contains(other, "sign-release-assets") {
			t.Errorf("%s uses sign-release-assets.sh", name)
		}
	}
	names, blocks := workflowJobs(text)
	signing := 0
	defer func() {
		if signing != 1 {
			t.Errorf("%d jobs of llama-compat.yml hold the signing key, expected 1", signing)
		}
	}()
	for i, j := range blocks {
		if !strings.Contains(j, "OUTPOST_SIGNING_KEY") {
			continue
		}
		signing++
		if strings.Count(j, "run:") != 1 || strings.Contains(j, "sh .github/sign-sums.sh") {
			t.Errorf("job %s does more with the signing key than run sign-llama-compat.sh", names[i])
		}
		if !strings.Contains(j, "sign-llama-compat.sh \"$TAG\" \"$ID\" \"$SUMS\"") || !strings.Contains(j, "needs.upload.outputs.sums") || !strings.Contains(j, "needs.upload.outputs.id") {
			t.Errorf("job %s signs without the checksums and the release id of this run's upload job", names[i])
		}
	}
}
