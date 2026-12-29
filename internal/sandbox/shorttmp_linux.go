//go:build linux

package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// A short name for the command's temporary folder. That folder is inside the job's folder, so that it ends with it, and
// its path is long. A unix socket's path may have 107 characters at most, so every program that puts one into TMPDIR
// failed with "invalid argument". Only the name is short: the files stay where they are.
//
// With a private file tree the folder is mounted at /tmp, which also serves programs that write there without asking
// TMPDIR. Elsewhere a link in the machine's /tmp leads to it. The link gives the command nothing: it still may
// open only its own folders, and it cannot change anything in the machine's /tmp.

const (
	shortTmpLinks  = "outpost-tmp-"
	shortTmpEnough = 32 // a folder with a path this short needs no other name
)

// useTmp makes the environment name dir where it names the temporary folder of the policy. HOME stays.
func (p *Policy) useTmp(dir string) {
	env := make([]string, len(p.Env))
	for i, kv := range p.Env {
		switch {
		case kv == "TMPDIR="+p.Tmp:
			kv = "TMPDIR=" + dir
		case strings.HasPrefix(kv, "JAVA_TOOL_OPTIONS="):
			kv = strings.Replace(kv, javaProperty("java.io.tmpdir", p.Tmp), javaProperty("java.io.tmpdir", dir), 1)
		}
		env[i] = kv
	}
	p.Env = env
}

// mountTmp gives the temporary folder its short name in the new root. It runs when the machine's own tree is gone from
// it, so a link that an earlier command left on the way can only lead to what this command is shown anyway.
func mountTmp(p *Policy) error {
	at := "/tmp"
	if err := os.Mkdir(at, 0o755); errors.Is(err, os.ErrExist) { // the node's owner opened something in it, or the job's folder is there
		at = "/outpost-tmp"
		err = os.Mkdir(at, 0o755)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := syscall.Mount(p.Tmp, at, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	p.useTmp(at)
	return nil
}

// linkTmp is the short name without a private file tree. The command's watcher removes the link when the command has
// ended. Where the node's owner opened /tmp to commands there is none: a command could put a real folder in its place,
// and what it wrote there would stay on the machine.
func linkTmp(p *Policy, in string) {
	if len(p.Tmp) <= shortTmpEnough || !filepath.IsAbs(p.Tmp) {
		return
	}
	for _, d := range p.RW {
		if r, err := filepath.EvalSymlinks(d); err == nil {
			d = r
		}
		if d == in || d == "/" || strings.HasPrefix(in, d+"/") {
			return
		}
	}
	dropDeadLinks(in)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	link := filepath.Join(in, shortTmpLinks+hex.EncodeToString(b))
	if os.Symlink(p.Tmp, link) != nil { // no /tmp to write in: the long name still works for most programs
		return
	}
	p.TmpLink = link
	p.useTmp(link)
}

// dropDeadLinks removes the links of commands whose folder is gone: a node that was killed could not do it.
func dropDeadLinks(in string) {
	links, _ := filepath.Glob(filepath.Join(in, shortTmpLinks+"*"))
	for _, l := range links {
		st, err := os.Lstat(l)
		if err != nil || st.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if s, ok := st.Sys().(*syscall.Stat_t); !ok || int(s.Uid) != os.Getuid() {
			continue
		}
		if _, err := os.Stat(l); errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(l)
		}
	}
}

func (p *Policy) unlinkTmp() {
	if p.TmpLink != "" {
		_ = os.Remove(p.TmpLink)
		p.TmpLink = ""
	}
}

func tmpProblem(err error) error { return fmt.Errorf("a short temporary folder: %w", err) }
