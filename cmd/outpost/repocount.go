package main

// The pushed state (state_stream.go) shows each project's file count and is
// rebuilt every second while a browser tab is open. Walking every project's
// folder that often is wasted work on a large repository (node_modules, a
// vendor folder), so the count is cached for a few seconds.

import (
	"io/fs"
	"maps"
	"path/filepath"
	"sync"
	"time"
)

const repoCountTTL = 10 * time.Second

type repoCount struct {
	n  int
	at time.Time
}

var repoCounts = struct {
	mu sync.Mutex
	m  map[string]repoCount
}{m: map[string]repoCount{}}

// countRepoFiles is len(listRepo(dir)), at most repoCountTTL old.
func countRepoFiles(dir string) int {
	now := time.Now()
	repoCounts.mu.Lock()
	rc, ok := repoCounts.m[dir]
	repoCounts.mu.Unlock()
	if ok && now.Sub(rc.at) < repoCountTTL {
		return rc.n
	}
	n := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if err == nil && d.Type().IsRegular() { // as listRepo: no links
			n++
		}
		return nil
	})
	repoCounts.mu.Lock()
	if len(repoCounts.m) >= 200 { // the folders of deleted projects and tasks would stay for good
		maps.DeleteFunc(repoCounts.m, func(_ string, rc repoCount) bool { return now.Sub(rc.at) >= repoCountTTL })
	}
	repoCounts.m[dir] = repoCount{n, now}
	repoCounts.mu.Unlock()
	return n
}

// forgetRepoCount drops the count of a folder whose files were just replaced.
func forgetRepoCount(dir string) {
	repoCounts.mu.Lock()
	delete(repoCounts.m, dir)
	repoCounts.mu.Unlock()
}
