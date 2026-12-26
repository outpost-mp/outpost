package main

// Replacing the installed outpost.exe on a Windows service node.
//
// A web-UI update puts the new version into <data>\agent and leaves C:\ProgramData\outpost\outpost.exe alone. That
// file is the launcher (the service itself), and also what the tray and `uninstall node` run, so on a machine that
// was only ever updated from the web UI those stayed at the first installed version for good.
//
// It is not replaced at every update: the launcher is what starts an older version again when a new one fails, so
// it should change as rarely as possible. launcherInfo says when it must, and since generation 1 the tray
// switches to the newest version by itself (tray_newest_windows.go).
//
// Windows lets a running program be renamed but not overwritten, so the swap takes two renames, and a power cut
// between them would leave the service without a program. Therefore the service is pointed at the new file under
// its other name first. At every moment the program the service is set to start exists and is whole:
//
//	1. outpost.new.exe is written, checked, run once (`version`)   service -> outpost.exe (old)
//	2. the service is set to start outpost.new.exe                 service -> outpost.new.exe
//	3. outpost.exe is renamed to outpost.old-<n>.exe               service -> outpost.new.exe
//	4. outpost.exe is written, another copy of this version         service -> outpost.new.exe
//	5. the service is set to start outpost.exe                     service -> outpost.exe (new)
//
// Whatever is left of a swap that was cut off is finished or cleaned up at the next connection. The running service
// goes on as the old program until it is started the next time.

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// launcherInfo is how a program file says its launcher generation. The number goes up by one when something the installed outpost.exe itself does must reach nodes that are
// only updated from the web UI: the service loop, the tray's switch to the newest version, `uninstall node`, or passing
// typed commands on to the version the node runs (2, typed_command.go).
// Do not raise it for anything else.
const launcherInfo = "OUTPOST_LAUNCHER|2|"

var launcherInfoRe = regexp.MustCompile(`OUTPOST_LAUNCHER\|([0-9]{1,6})\|`)

// launcherGeneration is this program's own. It is read from launcherInfo when it is needed, which is also what keeps
// the text in the program file (build.sh checks that it is there).
func launcherGeneration() int {
	n, _ := strconv.Atoi(strings.Split(launcherInfo, "|")[1])
	return n
}

// launcherGenerationOf reads a program file's generation; 0 for one from before there was such a thing.
func launcherGenerationOf(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	s, err := findMarker(f, launcherInfoRe)
	if err != nil || s == "" {
		return 0, err
	}
	return strconv.Atoi(s)
}

// findMarker returns what re's first group matches first in r ("" without a match), reading a piece at a time.
func findMarker(r io.Reader, re *regexp.Regexp) (string, error) {
	const keep = 256 // more than the longest match, so one that lies across two pieces is seen whole
	buf := make([]byte, 1<<20)
	have := 0
	for {
		n, err := io.ReadFull(r, buf[have:])
		have += n
		if m := re.FindSubmatch(buf[:have]); m != nil {
			return string(m[1]), nil
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		have = copy(buf, buf[have-keep:have])
	}
}

// launcherSwap is one node's swap. The functions are what differs between Windows and the tests.
type launcherSwap struct {
	exe  string // C:\ProgramData\outpost\outpost.exe
	self string // the running version, in <data>\agent

	servicePath    func() (string, error) // the program the service is set to start
	setServicePath func(string) error
	prepare        func(path string) error // rights and a test run of the new file
	rename         func(from, to string) error
	done           func(step int) // tests cut the swap off here; nil otherwise
}

func (s launcherSwap) step(n int) {
	if s.done != nil {
		s.done(n)
	}
}

func (s launcherSwap) newExe() string { return strings.TrimSuffix(s.exe, ".exe") + ".new.exe" }
func (s launcherSwap) oldName() string {
	return fmt.Sprintf("%s.old-%d.exe", strings.TrimSuffix(s.exe, ".exe"), time.Now().UnixNano())
}
func (s launcherSwap) oldExes() []string {
	left, _ := filepath.Glob(strings.TrimSuffix(s.exe, ".exe") + ".old-*.exe")
	return left
}

// run does what is needed, and reports whether outpost.exe was replaced. An error means that the service still has
// a whole program to start: the old one, or the new one under its other name.
func (s launcherSwap) run() (bool, error) {
	path, err := s.servicePath()
	if err != nil {
		return false, fmt.Errorf("reading the service's settings: %w", err)
	}
	onNew := strings.EqualFold(path, s.newExe())
	if !onNew && !strings.EqualFold(path, s.exe) {
		log.Printf("leaving the installed outpost.exe alone: the service's command is not the one the installer sets")
		return false, nil
	}
	gen, err := launcherGenerationOf(s.exe)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err == nil && gen >= launcherGeneration() {
		if onNew { // cut off after step 4
			if err := s.setServicePath(s.exe); err != nil {
				return false, err
			}
		}
		s.tidy()
		return false, nil
	}

	if !onNew {
		if err != nil {
			return false, err // no outpost.exe and the service expects it: not something a swap leaves behind
		}
		if fileExists(s.newExe()) {
			// From a swap that was cut off. The service may be running from it, and then it can be renamed only.
			if err := s.rename(s.newExe(), s.oldName()); err != nil {
				return false, err
			}
		}
		if err := s.writeCopy(s.newExe(), 2); err != nil { // room for the second copy as well
			os.Remove(s.newExe())
			return false, err
		}
		s.step(1)
		if err := s.setServicePath(s.newExe()); err != nil {
			// It may have been saved all the same, so the new file stays; the next connection looks again.
			return false, fmt.Errorf("changing the service's program: %w", err)
		}
		s.step(2)
	}
	aside := ""
	if fileExists(s.exe) {
		aside = s.oldName()
		if err := s.rename(s.exe, aside); err != nil {
			// The old program is where it was. Go back to it.
			if back := s.setServicePath(s.exe); back != nil {
				return false, fmt.Errorf("%w (the service now starts %s)", err, s.newExe())
			}
			os.Remove(s.newExe())
			return false, err
		}
		s.step(3)
	}
	// A second copy, not a second name (hard link) for the first: Windows removes no name of a running program, so
	// outpost.new.exe would stay for as long as the service runs outpost.exe.
	if err := s.writeCopy(s.exe, 1); err != nil {
		if aside != "" {
			if s.rename(aside, s.exe) == nil && flushNames(filepath.Dir(s.exe)) == nil && s.setServicePath(s.exe) == nil {
				os.Remove(s.newExe())
			}
		}
		return false, err
	}
	s.step(4)
	if err := s.setServicePath(s.exe); err != nil {
		return true, fmt.Errorf("changing the service's program back: %w", err)
	}
	s.step(5)
	return true, nil // the other name is removed at a later start: by then the service's setting is surely on disk
}

// writeCopy puts a checked copy of the running version at dst, if there is room for that many. It never copies
// outpost.new.exe: after a cut-off swap that can be an older version than the one that goes on with it.
func (s launcherSwap) writeCopy(dst string, copies int64) error {
	want, size, err := fileSHA256(s.self)
	if err != nil {
		return err
	}
	if err := roomForUpdate(filepath.Dir(s.exe), copies*size); err != nil {
		return err
	}
	return s.place(s.self, dst, want)
}

// place copies src to dst so that dst is never there half written, and only with the right to run it.
func (s launcherSwap) place(src, dst, want string) error {
	tmp := filepath.Join(filepath.Dir(s.exe), "outpost.tmp.exe") // .exe, or Windows would not run it
	defer os.Remove(tmp)
	os.Remove(tmp)
	if err := copyFile(src, tmp, 0o755); err != nil {
		return err
	}
	if got, _, err := fileSHA256(tmp); err != nil || got != want {
		return fmt.Errorf("the copy of %s is damaged (%v)", src, err)
	}
	if err := s.prepare(tmp); err != nil {
		return err
	}
	if err := renameSynced(tmp, dst); err != nil {
		return err
	}
	return flushNames(filepath.Dir(dst))
}

// flushNames puts the renames and new names in a folder on disk. Windows cannot flush a folder, and a program that
// runs cannot be opened for that. But its file system writes its journal in order, so flushing a file made after
// them takes them along.
func flushNames(dir string) error {
	f, err := os.CreateTemp(dir, "outpost.flush-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.WriteString("x"); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

// tidy removes what a finished swap no longer needs. A program that still runs cannot be removed; the next start tries again.
func (s launcherSwap) tidy() {
	os.Remove(s.newExe())
	for _, p := range s.oldExes() {
		os.Remove(p)
	}
}

func logLauncherSwap(replaced bool, err error) {
	switch {
	case err != nil:
		log.Printf("could not replace the installed outpost.exe with this version (the node keeps working, trying again at its next start): %v", explainErr(err))
	case replaced:
		log.Printf("replaced the installed outpost.exe with %s; the service uses it from its next start", Version)
	}
}
