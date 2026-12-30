package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"outpost/internal/sandbox"
)

// Where a command that runs without the sandbox puts its temporary files. That is every command on macOS and Windows,
// and on Linux those of a node whose sandbox is off. In the machine's own folder for them (test runs, compilers, half
// written results) they stayed after the job. Now they are in the folder beside the job's, as in the sandbox, and go
// with it (deleteWorkspace). The command's home stays the account's: the settings of its tools are there.

const (
	jobTmpLinks  = "outpost-tmp-" // as in internal/sandbox/shorttmp_linux.go, which removes dead ones as well
	jobTmpEnough = 32             // a path this short needs no other name
)

// jobTempEnv makes the temporary folder for the commands in the job's folder dir and returns the settings that lead a
// command there. Call done when the command has ended.
//
// The folder's path is long, and on a Mac it has a space in it. A unix socket's path may have about 100 characters, and
// scripts forget their quotes. So a command gets a link in /tmp with a short name instead. The files are never there.
func jobTempEnv(dir string) (env []string, done func()) {
	done = func() {}
	tmp := sandbox.TmpDir(dir)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		log.Printf("no temporary folder beside %s: %v. The command uses the machine's", filepath.Base(dir), explainErr(err))
		return nil, done
	}
	if runtime.GOOS == "windows" {
		return []string{"TEMP=" + tmp, "TMP=" + tmp}, done
	}
	if len(tmp) > jobTmpEnough || strings.ContainsAny(tmp, " \t") {
		dropDeadTmpLinks("/tmp")
		link := filepath.Join("/tmp", jobTmpLinks+randHex(8))
		if os.Symlink(tmp, link) == nil { // without it the long name still works for most programs
			tmp, done = link, func() { _ = os.Remove(link) }
		}
	}
	env = []string{"TMPDIR=" + tmp}
	if !strings.ContainsAny(tmp, " \t\"'") { // Java does not ask TMPDIR
		env = append(env, "JAVA_TOOL_OPTIONS="+strings.TrimSpace(os.Getenv("JAVA_TOOL_OPTIONS")+" -Djava.io.tmpdir="+tmp))
	}
	return env, done
}

// dropDeadTmpLinks removes the links of jobs whose folder is gone: a node that was killed could not do it.
func dropDeadTmpLinks(in string) {
	links, _ := filepath.Glob(filepath.Join(in, jobTmpLinks+"*"))
	for _, l := range links {
		if st, err := os.Lstat(l); err != nil || st.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if _, err := os.Stat(l); errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(l) // in /tmp only that of this account can be removed
		}
	}
}
