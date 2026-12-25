package main

// Size-capped log files. node.log (Windows service) and tray.log (all
// desktops) used to grow forever on machines that run for months. A rotating
// file keeps the current log under logMaxBytes and one previous copy (.old).

import (
	"io"
	"log"
	"os"
	"sync"
	"time"
)

const logMaxBytes = 10 << 20

type rotatingFile struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
	max  int64
	held time.Time // a rename failed (file held open elsewhere): don't retry until then
}

func openRotating(path string, max int64) (*rotatingFile, error) {
	r := &rotatingFile{path: path, max: max}
	if fi, err := os.Stat(path); err == nil && fi.Size() > max {
		_ = os.Rename(path, path+".old")
	}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	r.f = f
	r.size = 0
	if fi, err := f.Stat(); err == nil {
		r.size = fi.Size()
	}
	return nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size+int64(len(p)) > r.max && r.size > 0 && time.Now().After(r.held) {
		_ = r.f.Close()
		if os.Rename(r.path, r.path+".old") != nil && copyLogAside(r.path) != nil {
			r.held = time.Now().Add(10 * time.Minute)
		}
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// copyLogAside does without the rename: on Windows a file cannot be renamed while another process has it open, and a
// per-user launcher from before releaseEnvLog keeps node.log open for as long as the node runs. The copy is whole
// before it takes the place of the .old that is there, and the log is emptied only then.
func copyLogAside(path string) error {
	tmp := path + ".old.tmp"
	if err := copyFile(path, tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path+".old"); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Truncate(path, 0)
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f.Close()
}

var _ io.WriteCloser = (*rotatingFile)(nil)

// logToFileFromEnv sends this process's log to a rotating file when the
// process that started it (service, tray, LaunchAgent) set OUTPOST_LOG_FILE.
func logToFileFromEnv() {
	p := os.Getenv("OUTPOST_LOG_FILE")
	if p == "" {
		return
	}
	if r, err := openRotating(p, logMaxBytes); err == nil {
		envLog = r
		log.SetOutput(r)
	}
}

// envLog is the log file logToFileFromEnv opened.
var envLog *rotatingFile

// releaseEnvLog is for a launcher whose child writes the same log: from here on this process opens the file for each
// of its few lines only, so the child can rename it (Windows does not while anybody has it open).
func releaseEnvLog() {
	if envLog == nil || log.Writer() != io.Writer(envLog) {
		return
	}
	log.SetOutput(lineLog(envLog.path))
	_ = envLog.Close()
	envLog = nil
}

// lineLog appends each line to the file it names and keeps nothing open.
type lineLog string

func (p lineLog) Write(b []byte) (int, error) {
	f, err := os.OpenFile(string(p), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}
