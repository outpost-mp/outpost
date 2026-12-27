package main

// A llama.cpp build whose files were damaged on the node's disk. It still counts as installed, so no load of any model would
// ever work again and nothing would replace it. The SHA-256 of every file is noted when a build is installed, and compared
// when a model does not start.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// buildSumsFile is in a build's folder and holds path -> SHA-256 of its files.
const buildSumsFile = ".outpost-sums.json"

func noteBuildSums(dir string) {
	sums := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if sum, _, err := fileSHA256(p); err == nil {
			r, _ := filepath.Rel(dir, p)
			sums[filepath.ToSlash(r)] = sum
		}
		return nil
	})
	b, _ := json.Marshal(sums)
	if err := writeFileAtomic(filepath.Join(dir, buildSumsFile), b, 0o644); err != nil {
		log.Printf("the checksums of %s could not be saved: %v", dir, explainErr(err))
	}
}

// damagedBuildFile names a file of a build that is not as it was installed, "" when all are or nothing is known (a build
// installed by an older version).
func damagedBuildFile(dir string) string {
	var sums map[string]string
	b, err := os.ReadFile(filepath.Join(dir, buildSumsFile))
	if err != nil || json.Unmarshal(b, &sums) != nil {
		return ""
	}
	for f, want := range sums {
		if got, _, err := fileSHA256(filepath.Join(dir, filepath.FromSlash(f))); err != nil || got != want {
			return f
		}
	}
	return ""
}

var buildChecked atomic.Int64 // when a build was last found whole (Unix time): not again within the hour

// runtimeAfterFailure checks the llama.cpp build after a model did not start. A damaged one is no longer counted as
// installed, so the next load brings a fresh one.
func (n *Node) runtimeAfterFailure(rt *runtimeRecord) error {
	if time.Since(time.Unix(buildChecked.Load(), 0)).Abs() < time.Hour {
		return nil
	}
	f := damagedBuildFile(filepath.Join(n.llamaDir(), rt.Build+"-"+rt.Variant))
	if f == "" {
		buildChecked.Store(time.Now().Unix())
		return nil
	}
	cur := filepath.Join(n.llamaDir(), "current.json")
	os.Remove(cur + ".bak") // first, or it would be taken for the copy of a missing file
	os.Remove(cur)
	// They run from the same folder, and Windows does not replace a running program. After the removal: a request that is
	// cut off here would start its server again at once.
	n.stopSmallServers()
	n.resendHello()
	return fmt.Errorf("llama.cpp %s on this node is damaged (%s is not as it was installed). Load the model again: that installs it afresh; if it happens again, check the disk", rt.Build, f)
}
