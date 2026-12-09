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
	"strings"
	"time"
)

// Add node hands out the controller's own version. A controller that is a few versions behind the newest
// release would otherwise give a new node a program newer than the controller itself, a pairing nothing
// tests. When the stored program for a platform is newer than this controller, the release that matches
// the controller (tag v<Version>) is fetched into releases/addnode/<platform>/ and the one-paste install
// serves that copy. The stored programs, and so every update of a node, stay the newest. If the matching
// release is gone, the newest one is handed out as before.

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

// addNodeBuild is the release and file the one-paste install serves for p: the stored program when it
// is this controller's version, else the add-node copy of it, else whatever is stored.
func (c *Controller) addNodeBuild(p string) (*Release, string) {
	if !knownPlatform(p) { // p comes from the URL: never let it into a file path unchecked
		return nil, ""
	}
	c.mu.Lock()
	rel := c.releases[p]
	c.mu.Unlock()
	if rel != nil && rel.Version == Version {
		return rel, c.releasePath(p)
	}
	if cp := c.addNodeCopy(p); cp != nil {
		return cp, c.addNodePath(p)
	}
	if rel == nil {
		return nil, ""
	}
	return rel, c.releasePath(p)
}

// addNodeNeedsLocked lists the platforms whose stored program is newer than this controller and
// that have no copy of the controller's version yet. Only the Stable channel has such a release to fetch.
func (c *Controller) addNodeNeedsLocked() []string {
	if ghBranchRe.MatchString(c.settings.GitHubBranch) {
		return nil
	}
	var out []string
	for _, p := range allPlatforms {
		if rel := c.releases[p]; rel != nil && compareVersions(rel.Version, Version) > 0 && c.addNodeCopy(p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func (c *Controller) addNodeStaleLocked() bool { return len(c.addNodeNeedsLocked()) > 0 }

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
	list, err := s.listReleases(ctx, token)
	if err != nil {
		return ghLatest{}, err
	}
	for _, r := range list {
		if r.Tag == tag && !r.Draft {
			return r.ghLatest, nil
		}
	}
	return ghLatest{}, errors.New("release " + tag + " not found")
}

// fetchAddNodeCopies runs after an update check: once Add node has been used, it fetches the release that
// matches this controller for every platform whose stored program is newer. A failure is logged and the
// newest program is handed out instead.
func (c *Controller) fetchAddNodeCopies(ctx context.Context) {
	c.mu.Lock()
	var need []string
	if c.ghWantAll && !c.settings.GitHubUpdatesOff {
		need = c.addNodeNeedsLocked()
	}
	c.mu.Unlock()
	if len(need) == 0 {
		return
	}
	err := c.fetchAddNodeTag(ctx, need)
	if err != nil {
		c.setGH(func(s *ghUpdateState) { s.AddNodeTried = time.Now() }) // not retried by every click
		log.Printf("add node: could not fetch v%s for %s, handing out the newest release instead: %v", Version, strings.Join(need, ", "), err)
	}
}

func (c *Controller) fetchAddNodeTag(ctx context.Context, plats []string) error {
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
		return errors.New("release " + tag + " has no SHA256SUMS file")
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
	if sumsSigRequired(src, "") {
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
		c.setGH(func(s *ghUpdateState) { s.Busy = "downloading " + p })
		if err := c.storeAddNodeCopy(ctx, src, a, p, sums[name], token); err != nil {
			errs = append(errs, name+": "+err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (c *Controller) storeAddNodeCopy(ctx context.Context, src updSource, a ghAsset, p, wantSum, token string) error {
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
	dst := c.addNodePath(p)
	_ = os.RemoveAll(c.addNodeDir(p))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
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
