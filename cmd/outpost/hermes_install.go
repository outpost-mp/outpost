package main

// Installing Hermes and keeping it up to date. Outpost takes the image that Hermes's makers publish, by its address at
// Docker Hub, and unpacks it into a folder of its own (internal/ociimage): no container engine, and nothing of it in
// Outpost's own releases.
//
// A new version is first started on its own, with an empty home, before anybody's Hermes is moved to it. The version
// before stays on the disk, and everything goes back to it when somebody's Hermes that ran before does not start.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"outpost/internal/netguard"
	"outpost/internal/ociimage"
	"outpost/internal/store"
)

const (
	hermesImage  = "nousresearch/hermes-agent"
	hermesTag    = "stable"
	hermesGrowth = 4 // unpacked it takes about three times its download, which is there at the same time
)

func hermesRepo() *ociimage.Repo {
	return &ociimage.Repo{Base: cmp.Or(os.Getenv("OUTPOST_HERMES_REGISTRY"), "https://registry-1.docker.io"), Name: hermesImage, Client: &http.Client{}}
}

func hermesID(digest string) string {
	d := strings.TrimPrefix(digest, "sha256:")
	return d[:min(len(d), 20)]
}

// hermesLook asks what the newest version is and notes whether it is another one than the installed.
func (c *Controller) hermesLook(ctx context.Context) (*ociimage.Repo, *ociimage.Image, error) {
	repo := hermesRepo()
	var im *ociimage.Image
	err := errors.New("local-only mode is on (Settings → Security and tokens), so nothing can be downloaded")
	if !netguard.On() {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		im, err = repo.Resolve(ctx, hermesTag, runtime.GOARCH)
	}
	h := &c.herm
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.Checked, h.st.CheckErr = time.Now(), ""
	if err != nil {
		h.st.CheckErr = explainErr(err)
	} else {
		h.st.Newer = h.st.Version != nil && h.st.Version.ID != hermesID(im.Digest)
	}
	_ = h.saveLocked()
	return repo, im, err
}

func (c *Controller) handleHermesCheck(w http.ResponseWriter, r *http.Request) {
	if _, _, err := c.hermesLook(r.Context()); err != nil {
		writeJSON(w, 502, map[string]string{"error": "could not look for a new version: " + explainErr(err)})
		return
	}
	writeJSON(w, 200, c.hermesView(c.me(r)))
}

// handleHermesInstall installs Hermes, or the newest version of it.
func (c *Controller) handleHermesInstall(w http.ResponseWriter, r *http.Request) {
	h := &c.herm
	if why := h.host.missing(); why != "" {
		writeJSON(w, 409, map[string]string{"error": why})
		return
	}
	if !h.begin("Looking for the newest version") {
		writeJSON(w, 409, map[string]string{"error": "Hermes is already being installed, updated or removed"})
		return
	}
	c.audit(r, "hermes.install", "")
	go func() { h.end(c.hermesInstall(context.Background())) }()
	writeJSON(w, 200, c.hermesView(c.me(r)))
}

func (c *Controller) hermesInstall(ctx context.Context) error {
	h := &c.herm
	repo, im, err := c.hermesLook(ctx)
	if err != nil {
		return err
	}
	id := hermesID(im.Digest)
	h.mu.Lock()
	old := h.st.Version
	h.mu.Unlock()
	if old != nil && old.ID == id {
		return nil
	}
	if need := im.Size()*hermesGrowth + hermesLowDisk; int64(diskFree(c.dataDir)) < need {
		return fmt.Errorf("Hermes needs %s of free disk on the controller while it is installed, and %s is free", humanBytes(need), humanBytes(int64(diskFree(c.dataDir))))
	}
	v, err := c.hermesFetch(ctx, repo, im, id)
	if err != nil {
		return err
	}
	h.step("Trying the new version", 0, 0)
	if err := c.hermesTrial(v); err != nil {
		c.hermesBad(id)
		_ = os.RemoveAll(filepath.Join(hermesVersions(h.dir), id))
		return fmt.Errorf("Hermes %s was downloaded but did not start on this controller: %w", v.Name, err)
	}
	return c.hermesSwitch(v, old)
}

// hermesFetch downloads an image and unpacks it as version id.
func (c *Controller) hermesFetch(ctx context.Context, repo *ociimage.Repo, im *ociimage.Image, id string) (*hermesVersion, error) {
	h := &c.herm
	size, load, dir := im.Size(), filepath.Join(h.dir, "download"), filepath.Join(hermesVersions(h.dir), id)
	if err := os.MkdirAll(hermesVersions(h.dir), 0o700); err != nil {
		return nil, err
	}
	h.step("Downloading", 0, size)
	files, err := repo.Fetch(ctx, im, load, func(n int64) { h.step("Downloading", n, size) })
	if err != nil {
		return nil, fmt.Errorf("the download stopped: %w", err)
	}
	h.step("Unpacking", 0, int64(len(files)))
	part := dir + ".part"
	rootfs := filepath.Join(part, "rootfs")
	if err := errors.Join(os.RemoveAll(part), os.RemoveAll(dir), os.MkdirAll(rootfs, 0o755)); err != nil {
		return nil, err
	}
	if err := ociimage.Unpack(ctx, files, rootfs, func(n int) { h.step("Unpacking", int64(n), int64(len(files))) }); err != nil {
		_ = os.RemoveAll(part)
		return nil, err
	}
	v := &hermesVersion{ID: id, Built: im.Built, Env: im.Env, Name: im.Built.Format("2006-01-02")}
	if err := hermesPrepareRoot(rootfs, v); err != nil {
		_ = os.RemoveAll(part)
		return nil, err
	}
	if err := errors.Join(store.SyncTree(part), os.Rename(part, dir)); err != nil {
		return nil, err
	}
	_ = os.RemoveAll(load)
	return v, nil
}

// hermesPrepareRoot makes the places where a box's folders are mounted (the unit's root is read-only) and reads what the
// version calls itself. The files are the image's: os.Root keeps a link among them from leading out.
func hermesPrepareRoot(rootfs string, v *hermesVersion) error {
	r, err := os.OpenRoot(rootfs)
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := r.Stat("opt/hermes/.venv/bin/hermes"); err != nil {
		if _, err := r.Lstat("opt/hermes/.venv/bin/hermes"); err != nil {
			return errors.New("the download holds no Hermes where Outpost looks for it: its makers may have changed how it is packed, and Outpost needs an update for that")
		}
	}
	for _, d := range []string{"opt/data", "run/outpost", "tmp", "var/tmp", "proc", "sys", "dev", "root", "etc"} {
		if err := r.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("prepare %s: %w", d, err)
		}
	}
	for _, f := range []string{"outpost", "etc/passwd", "etc/group"} {
		fh, err := r.OpenFile(f, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("prepare %s: %w", f, err)
		}
		fh.Close()
	}
	if b, err := r.ReadFile("opt/hermes/install-stamp.json"); err == nil {
		var s struct {
			Display string `json:"displayVersion"`
		}
		if json.Unmarshal(b, &s) == nil && s.Display != "" {
			v.Name = shortText(s.Display, 40)
		}
	}
	return nil
}

// hermesTrial starts a version once with an empty home.
func (c *Controller) hermesTrial(v *hermesVersion) error {
	h := &c.herm
	h.turn.Lock()
	b := newHermesBox("", 0, strings.Repeat("0", 64)) // number 0, which no account has
	clean := func() error {
		b.close()
		return errors.Join(h.host.stop(hermesUnit(0)), os.RemoveAll(hermesHome(h.dir, 0)), os.RemoveAll(hermesBoxDir(h.dir, 0)))
	}
	err := h.host.stop(hermesUnit(0))
	if err == nil {
		err = os.RemoveAll(hermesHome(h.dir, 0))
	}
	if err == nil {
		err = c.launchBox(b, v)
	}
	h.turn.Unlock()
	if err == nil {
		err = b.untilReady()
	}
	return errors.Join(err, clean())
}

// untilReady waits for a box that was started. watchBox keeps the time limit.
func (b *hermesBox) untilReady() error {
	for {
		switch state, why := b.stateNow(); state {
		case "running":
			return nil
		case "failed":
			return errors.New(why)
		}
		select {
		case <-b.quit:
			if state, why := b.stateNow(); state == "failed" {
				return errors.New(why)
			}
			return errors.New("it was stopped")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (c *Controller) hermesBad(id string) {
	c.herm.mu.Lock()
	defer c.herm.mu.Unlock()
	c.herm.st.Bad, c.herm.st.Newer = id, true
	_ = c.herm.saveLocked()
}

// hermesUse makes v the version every Hermes runs and restarts those that run. It returns how many of those that were
// up did not come up again, and why the first did not.
func (c *Controller) hermesUse(v, prev *hermesVersion) (up, failed int, first, err error) {
	h := &c.herm
	h.turn.Lock() // a start under way is seen below, with the version it took
	h.mu.Lock()
	was := h.st
	if h.st.Version == nil {
		h.st.On = true // installing it is asking for it
	}
	h.st.Version, h.st.Prev, h.st.Newer = v, prev, false
	if err := h.saveLocked(); err != nil {
		h.st.Version, h.st.Prev, h.st.On, h.st.Newer = was.Version, was.Prev, was.On, was.Newer
		h.mu.Unlock()
		h.turn.Unlock()
		return 0, 0, nil, err
	}
	ran := map[string]bool{} // by account; false: it was not up, so its failing says nothing about v
	for id, b := range h.boxes {
		if state, _ := b.stateNow(); b.version != v.ID {
			ran[id] = state == "running"
		}
	}
	h.mu.Unlock()
	h.turn.Unlock()
	done := 0
	for id, wasUp := range ran {
		h.step("Restarting each Hermes", int64(done), int64(len(ran)))
		done++
		err := c.hermesStop(id)
		var b *hermesBox
		if err == nil {
			b, err = c.hermesStart(id, true)
		}
		if err == nil {
			err = b.untilReady()
		}
		if !wasUp || !h.onNow() || c.currentUser(id) == nil { // or it was switched off meanwhile
			continue
		}
		up++
		if err != nil {
			failed++
			if first == nil {
				first = err
			}
		}
	}
	return up, failed, first, nil
}

// hermesSwitch moves everybody to v, and back to old when most do not start on it. One that does not start alone stays
// down instead: what is in one person's Hermes must not keep everybody from an update.
func (c *Controller) hermesSwitch(v, old *hermesVersion) error {
	h := &c.herm
	h.mu.Lock()
	gone := h.st.Prev
	h.mu.Unlock()
	up, failed, why, err := c.hermesUse(v, old)
	if err != nil {
		return err
	}
	if failed*2 > up && old != nil {
		_, _, _, back := c.hermesUse(old, gone)
		c.hermesBad(v.ID)
		if back == nil {
			_ = os.RemoveAll(filepath.Join(hermesVersions(h.dir), v.ID))
		}
		go c.deliverNotification("update_failed", "Hermes was not updated", "Hermes "+v.Name+" did not start for most accounts, so Outpost went back to "+old.Name+".", "")
		return errors.Join(fmt.Errorf("Hermes %s did not start for %s, so Outpost went back to %s: %w", v.Name, countOf(failed, "account"), old.Name, why), back)
	}
	h.wake.fire()
	h.step("Removing the version before last", 0, 0)
	if err := c.hermesTidy(); err != nil {
		log.Printf("Hermes: %v", err) // the next update tries again
	}
	if failed > 0 {
		return fmt.Errorf("Hermes is now %s, but it did not start for %s: %w", v.Name, countOf(failed, "account"), why)
	}
	return nil
}

// hermesTidy removes the versions that are neither in use nor the one to go back to, also what an installation that was
// cut off left. Only for the holder of begin.
func (c *Controller) hermesTidy() error {
	h := &c.herm
	var first error
	for _, name := range h.unused() {
		if err := os.RemoveAll(filepath.Join(hermesVersions(h.dir), name)); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (h *hermes) unused() (names []string) {
	ents, _ := os.ReadDir(hermesVersions(h.dir))
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range ents {
		if v, p := h.st.Version, h.st.Prev; (v == nil || v.ID != e.Name()) && (p == nil || p.ID != e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// hermesNightly looks for a new version once a night and installs it, unless that is switched off.
func (c *Controller) hermesNightly(now time.Time) {
	h := &c.herm
	h.mu.Lock()
	due := h.st.On && !h.st.NoAuto && h.st.Version != nil && !h.working && now.Hour() >= 2 && now.Hour() < 5 && now.Sub(h.st.Checked).Abs() > 12*time.Hour
	h.mu.Unlock()
	if !due || netguard.On() {
		return
	}
	_, im, err := c.hermesLook(context.Background())
	if err != nil {
		return // shown in Settings; the next night tries again
	}
	h.mu.Lock()
	skip := !h.st.Newer || h.st.Bad == hermesID(im.Digest)
	h.mu.Unlock()
	if skip || !h.begin("Updating Hermes") {
		return
	}
	go func() { h.end(c.hermesInstall(context.Background())) }()
}
