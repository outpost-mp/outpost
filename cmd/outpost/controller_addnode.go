package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Add node hands out the controller's own version, never a newer one: a node newer than its controller
// is a pairing nothing tests. When the stored program for a platform is another version, the first of
// these is served instead:
//
//  1. a copy of this controller's version in releases/addnode/<platform>/, kept when a newer program
//     replaced it (keepAddNodeCopy) or fetched from the release tagged v<Version>;
//  2. for the controller's own platform, the program the controller is running;
//  3. a stored program that is older than the controller (the controller then offers the node an update).
//
// With none of these the install is refused and says what to do (addNodeWhyNot). The stored programs, and
// so every update of a node, stay the newest.

func knownPlatform(p string) bool {
	for _, k := range allPlatforms {
		if k == p {
			return true
		}
	}
	return false
}

func (c *Controller) addNodeDir(p string) string { return filepath.Join(c.releasesDir(), "addnode", p) }

func (c *Controller) addNodePath(p string) string {
	goos, _, _ := strings.Cut(p, "-")
	return filepath.Join(c.addNodeDir(p), "outpost"+exeSuffix(goos))
}

// addNodeCopy returns the stored copy of this controller's version for p, or nil.
func (c *Controller) addNodeCopy(p string) *Release {
	b, err := os.ReadFile(filepath.Join(c.addNodeDir(p), "release.json"))
	if err != nil {
		return nil
	}
	var r Release
	if json.Unmarshal(b, &r) != nil || r.Platform != p || r.Version != Version {
		return nil
	}
	if _, err := os.Stat(c.addNodePath(p)); err != nil {
		return nil
	}
	return &r
}

// ownProgram finds the running controller's program file; tests replace it.
var ownProgram = os.Executable

// ownBuildCache remembers what the running program's file was found to be, so it is read once.
type ownBuildCache struct {
	mu   sync.Mutex
	path string
	size int64
	mod  time.Time
	rel  *Release // nil: the file is not this version (it was replaced on disk) or could not be read
}

// ownBuild is the running controller's program as a release, or nil when its file is no longer
// this version. It reads the whole file the first time, so do not call it with c.mu held.
func (c *Controller) ownBuild() (*Release, string) {
	path, err := ownProgram()
	if err != nil {
		return nil, ""
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, ""
	}
	o := &c.ownBuildC
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.path != path || o.size != fi.Size() || !o.mod.Equal(fi.ModTime()) {
		o.path, o.size, o.mod, o.rel = path, fi.Size(), fi.ModTime(), nil
		if p, v, err := inspectBinary(path); err == nil && p == thisPlatform() && v == Version {
			if sum, size, err := fileSHA256(path); err == nil {
				o.rel = &Release{Platform: p, Version: v, SHA256: sum, Bytes: size, FileName: releaseFileName(p)}
			}
		}
	}
	if o.rel == nil {
		return nil, ""
	}
	return o.rel, path
}

func (c *Controller) storedRelease(p string) *Release {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.releases[p]
}

// addNodeExact is a program for p of exactly this controller's version, or nil.
func (c *Controller) addNodeExact(p string) (*Release, string) {
	if rel := c.storedRelease(p); rel != nil && rel.Version == Version {
		return rel, c.releasePath(p)
	}
	if cp := c.addNodeCopy(p); cp != nil {
		return cp, c.addNodePath(p)
	}
	if p == thisPlatform() {
		return c.ownBuild()
	}
	return nil, ""
}

// addNodeBuild is the release and file the one-paste install serves for p, or nil when there is none
// that is not newer than this controller. Takes c.mu.
func (c *Controller) addNodeBuild(p string) (*Release, string) {
	if !knownPlatform(p) { // p comes from the URL: never let it into a file path unchecked
		return nil, ""
	}
	if rel, path := c.addNodeExact(p); rel != nil {
		return rel, path
	}
	if rel := c.storedRelease(p); rel != nil && compareVersions(rel.Version, Version) < 0 {
		return rel, c.releasePath(p)
	}
	return nil, ""
}

// addNodeOffer says which platforms Add node can serve now, and for those it cannot because the stored
// program is newer than this controller, that program's version. Takes c.mu.
func (c *Controller) addNodeOffer() (have []string, newer map[string]string) {
	have, newer = []string{}, map[string]string{}
	for _, p := range allPlatforms {
		if rel, _ := c.addNodeBuild(p); rel != nil {
			have = append(have, p)
		} else if rel := c.storedRelease(p); rel != nil {
			newer[p] = rel.Version
		}
	}
	sort.Strings(have)
	return have, newer
}

// addNodeFetchingLocked reports whether programs for Add node are being downloaded. After a failed try only a
// check that Add node itself started counts, so a routine check does not promise a program that will not come.
// c.mu must be held.
func (c *Controller) addNodeFetchingLocked() bool {
	return c.ghWantAll && (c.ghAllQueued || (c.ghState.Busy != "" && c.ghState.AddNodeTried.IsZero()))
}

// addNodeWhyNot tells the person at the new machine why there is no program for p and what to do.
func (c *Controller) addNodeWhyNot(p string) string {
	if !knownPlatform(p) {
		return "Outpost has no program for " + p + "."
	}
	c.mu.Lock()
	fetching := c.addNodeFetchingLocked()
	rel := c.releases[p]
	c.mu.Unlock()
	switch {
	case fetching:
		return "The controller is still downloading Outpost " + Version + " for " + p + ". Run the command again in a minute."
	case rel != nil:
		return "This controller runs Outpost " + Version + ", but the program it has for " + p + " is " + rel.Version +
			". A new node must not be newer than its controller. Update the controller on the Nodes page, then copy a new command from Add node."
	}
	return "The controller has no Outpost program for " + p + ". Upload version " + Version + " in Details of the update bar on the Nodes page, then run the command again."
}

// addNodeNeeds lists the platforms with no program of exactly this controller's version. Takes c.mu.
func (c *Controller) addNodeNeeds() []string {
	var out []string
	for _, p := range allPlatforms {
		if rel, _ := c.addNodeExact(p); rel == nil {
			out = append(out, p)
		}
	}
	return out
}

// keepAddNodeCopy is called just before a program of another version replaces the stored one for p. When
// the stored one is this controller's version it is kept for Add node: a branch build's release is
// deleted after a few newer builds, so it could not be fetched again.
func (c *Controller) keepAddNodeCopy(p, newVersion string) {
	rel := c.storedRelease(p)
	if rel == nil || rel.Version != Version || newVersion == Version {
		return
	}
	dst := c.addNodePath(p)
	_ = os.RemoveAll(c.addNodeDir(p))
	err := os.MkdirAll(filepath.Dir(dst), 0o700)
	if err == nil {
		err = os.Link(c.releasePath(p), dst) // no second copy on disk, and the stored file stays in place meanwhile
	}
	if err == nil {
		b, _ := json.MarshalIndent(rel, "", "  ")
		err = writeFileAtomic(filepath.Join(filepath.Dir(dst), "release.json"), b, 0o600)
	}
	if err != nil {
		_ = os.RemoveAll(c.addNodeDir(p))
		log.Printf("add node: could not keep v%s for %s: %v", Version, p, explainErr(err))
	}
}

// pruneAddNodeCopies removes copies that are no longer useful: another version than this controller's,
// or a stored program that is already this controller's version. Called when the releases are loaded.
func (c *Controller) pruneAddNodeCopies() {
	entries, _ := os.ReadDir(filepath.Join(c.releasesDir(), "addnode"))
	for _, e := range entries {
		p := e.Name()
		if !knownPlatform(p) {
			_ = os.RemoveAll(filepath.Join(c.releasesDir(), "addnode", p))
			continue
		}
		rel := c.releases[p]
		if c.addNodeCopy(p) == nil || (rel != nil && rel.Version == Version) {
			_ = os.RemoveAll(c.addNodeDir(p))
		}
	}
}

// releaseByTag finds one release by its tag.
func (s updSource) releaseByTag(ctx context.Context, token, tag string) (ghLatest, error) {
	if s.Kind == kindGitHub {
		var rel ghLatest
		if err := s.getJSON(ctx, s.repoAPI()+"/releases/tags/"+tag, token, &rel); err != nil {
			return rel, err
		}
		if rel.Tag != tag {
			return rel, errors.New("release " + tag + " not found")
		}
		return rel, nil
	}
	var found *ghLatest
	err := s.eachReleasePage(ctx, token, func(list []relEntry) bool {
		for i := range list {
			if list[i].Tag == tag && !list[i].Draft {
				found = &list[i].ghLatest
				return false
			}
		}
		return true
	})
	if err != nil {
		return ghLatest{}, err
	}
	if found == nil {
		return ghLatest{}, errors.New("release " + tag + " not found")
	}
	return *found, nil
}

// fetchAddNodeCopies runs after an update check: once Add node has been used, it fetches the release that
// matches this controller for every platform that has no program of this version.
func (c *Controller) fetchAddNodeCopies(ctx context.Context, run int) {
	c.mu.Lock()
	on := c.ghWantAll && !c.settings.GitHubUpdatesOff
	c.mu.Unlock()
	if !on {
		return
	}
	need := c.addNodeNeeds()
	if len(need) == 0 {
		return
	}
	if err := c.fetchAddNodeTag(ctx, run, need); err != nil {
		c.setGH(run, func(s *ghUpdateState) { s.AddNodeTried = time.Now() }) // not retried by every click
		log.Printf("add node: could not fetch v%s for %s: %v", Version, strings.Join(need, ", "), err)
	}
}

func (c *Controller) fetchAddNodeTag(ctx context.Context, run int, plats []string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	src, token, err := c.updResolved(ctx)
	if err != nil {
		return err
	}
	tag := "v" + Version
	rel, err := src.releaseByTag(ctx, token, tag)
	if err != nil {
		return err
	}
	assets := map[string]ghAsset{}
	for _, a := range rel.Assets {
		assets[a.Name] = a
	}
	sumAsset, ok := assets["SHA256SUMS"]
	if !ok {
		return errors.New("release " + tag + " has no SHA256SUMS file, so its files cannot be checked: pick another release")
	}
	sr, err := src.get(ctx, sumAsset.downloadURL(token != ""), "application/octet-stream", token)
	if err != nil {
		return err
	}
	sumBytes, err := io.ReadAll(io.LimitReader(sr.Body, maxSumsBytes))
	sr.Body.Close()
	if err != nil {
		return err
	}
	// Branch builds are not signed. One is accepted only while the owner follows a branch, as for updates;
	// on Stable every download must be signed, also when the controller itself is a branch build.
	channel := ""
	if isPrerelease(Version) {
		channel = c.ghBranch()
	}
	if sumsSigRequired(src, channel) {
		if err := checkSumsSig(ctx, src, tag, assets, sumBytes, token); err != nil {
			return err
		}
	}
	sums := parseSums(sumBytes)
	var errs []string
	for _, p := range plats {
		name := releaseFileName(p)
		a, ok := assets[name]
		if !ok || sums[name] == "" {
			errs = append(errs, name+" is not in release "+tag)
			continue
		}
		if !c.setGH(run, func(s *ghUpdateState) { s.Busy = "downloading " + p }) {
			return errSourceChanged
		}
		if err := c.storeAddNodeCopy(ctx, run, src, a, p, sums[name], token); err != nil {
			errs = append(errs, name+": "+err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (c *Controller) storeAddNodeCopy(ctx context.Context, run int, src updSource, a ghAsset, p, wantSum, token string) error {
	tmp, err := c.downloadReleaseAsset(ctx, src, a, wantSum, Version, token)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	platform, version, err := inspectBinary(tmp)
	if err != nil {
		return err
	}
	if platform != p {
		return fmt.Errorf("the file is a %s program, not %s", platform, p)
	}
	sum, size, err := fileSHA256(tmp)
	if err != nil {
		return err
	}
	if !c.setGH(run, func(*ghUpdateState) {}) { // the download took a while: this may no longer be the chosen source
		return errSourceChanged
	}
	dst := c.addNodePath(p)
	_ = os.RemoveAll(c.addNodeDir(p))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := renameSynced(tmp, dst); err != nil {
		return err
	}
	_ = os.Chmod(dst, 0o755)
	rel := &Release{Platform: p, Version: version, SHA256: sum, Bytes: size, Uploaded: time.Now(), FileName: a.Name}
	b, _ := json.MarshalIndent(rel, "", "  ")
	if err := writeFileAtomic(filepath.Join(filepath.Dir(dst), "release.json"), b, 0o600); err != nil {
		_ = os.RemoveAll(c.addNodeDir(p))
		return err
	}
	log.Printf("add node: stored v%s for %s (the controller's own version)", version, p)
	return nil
}
