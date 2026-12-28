package main

// Installing a sealed app and keeping it up to date. Outpost takes the image that its makers publish, by its address at
// their registry, and unpacks it into a folder of its own (internal/ociimage): no container engine, and nothing of it in
// Outpost's own releases.
//
// A new version is first started on its own, with an empty home, before anybody is moved to it. The version
// before stays on the disk, and everything goes back to it when most of the copies that ran before do not start.

import (
	"cmp"
	"context"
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
	sealedGrowth = 4 // unpacked it takes about three times its download, which is there at the same time
)

func (h *sealedApp) repo() *ociimage.Repo {
	return &ociimage.Repo{Base: cmp.Or(os.Getenv(h.kind.RegistryEnv), h.kind.Registry), Name: h.kind.Image, Client: &http.Client{}}
}

func sealedID(digest string) string {
	d := strings.TrimPrefix(digest, "sha256:")
	return d[:min(len(d), 20)]
}

// look asks what the newest version is and notes whether it is another one than the installed.
func (h *sealedApp) look(ctx context.Context) (*ociimage.Repo, *ociimage.Image, error) {
	repo := h.repo()
	var im *ociimage.Image
	err := errors.New("local-only mode is on (Settings → Security and tokens), so nothing can be downloaded")
	if !netguard.On() {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		im, err = repo.Resolve(ctx, h.kind.Tag, runtime.GOARCH)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.Checked, h.st.CheckErr = time.Now(), ""
	if err != nil {
		h.st.CheckErr = explainErr(err)
	} else {
		h.st.Newer = h.st.Version != nil && h.st.Version.ID != sealedID(im.Digest)
	}
	_ = h.saveLocked()
	return repo, im, err
}

func (h *sealedApp) handleCheck(w http.ResponseWriter, r *http.Request) {
	if _, _, err := h.look(r.Context()); err != nil {
		writeJSON(w, 502, map[string]string{"error": "could not look for a new version: " + explainErr(err)})
		return
	}
	writeJSON(w, 200, h.view(h.c.me(r)))
}

// handleInstall installs the app, or the newest version of it.
func (h *sealedApp) handleInstall(w http.ResponseWriter, r *http.Request) {
	if why := h.host.missing(h.kind.Name); why != "" {
		writeJSON(w, 409, map[string]string{"error": why})
		return
	}
	if !h.begin("Looking for the newest version") {
		writeJSON(w, 409, map[string]string{"error": h.kind.Name + " is already being installed, updated or removed"})
		return
	}
	h.c.audit(r, h.kind.ID+".install", "")
	go func() { h.end(h.install(context.Background())) }()
	writeJSON(w, 200, h.view(h.c.me(r)))
}

func (h *sealedApp) install(ctx context.Context) error {
	repo, im, err := h.look(ctx)
	if err != nil {
		return err
	}
	id := sealedID(im.Digest)
	h.mu.Lock()
	old := h.st.Version
	h.mu.Unlock()
	if old != nil && old.ID == id {
		return nil
	}
	if need := im.Size()*sealedGrowth + sealedLowDisk; int64(diskFree(h.c.dataDir)) < need {
		return fmt.Errorf(h.kind.Name+" needs %s of free disk on the controller while it is installed, and %s is free", humanBytes(need), humanBytes(int64(diskFree(h.c.dataDir))))
	}
	v, err := h.fetch(ctx, repo, im, id)
	if err != nil {
		return err
	}
	h.step("Trying the new version", 0, 0)
	if err := h.trial(v); err != nil {
		h.bad(id)
		_ = os.RemoveAll(filepath.Join(sealedVersions(h.dir), id))
		return fmt.Errorf(h.kind.Name+" %s was downloaded but did not start on this controller: %w", v.Name, err)
	}
	return h.switchTo(v, old)
}

// fetch downloads an image and unpacks it as version id.
func (h *sealedApp) fetch(ctx context.Context, repo *ociimage.Repo, im *ociimage.Image, id string) (*sealedVersion, error) {
	size, load, dir := im.Size(), filepath.Join(h.dir, "download"), filepath.Join(sealedVersions(h.dir), id)
	if err := os.MkdirAll(sealedVersions(h.dir), 0o700); err != nil {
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
	v := &sealedVersion{ID: id, Built: im.Built, Env: im.Env, Name: im.Built.Format("2006-01-02")}
	if err := h.prepareRoot(rootfs, v, im); err != nil {
		_ = os.RemoveAll(part)
		return nil, err
	}
	if err := errors.Join(store.SyncTree(part), os.Rename(part, dir)); err != nil {
		return nil, err
	}
	_ = os.RemoveAll(load)
	return v, nil
}

// prepareRoot makes the places where a box's folders are mounted (the unit's root is read-only) and reads what the
// version calls itself. The files are the image's: os.Root keeps a link among them from leading out.
func (h *sealedApp) prepareRoot(rootfs string, v *sealedVersion, im *ociimage.Image) error {
	r, err := os.OpenRoot(rootfs)
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := r.Stat(h.kind.Program); err != nil {
		if _, err := r.Lstat(h.kind.Program); err != nil {
			return errors.New("the download holds no " + h.kind.Name + " where Outpost looks for it: its makers may have changed how it is packed, and Outpost needs an update for that")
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
	if name := h.kind.version(r, im); name != "" {
		v.Name = shortText(name, 40)
	}
	return nil
}

// trial starts a version once with an empty home.
func (h *sealedApp) trial(v *sealedVersion) error {
	h.turn.Lock()
	b := newSealedBox(h.kind, "", 0, strings.Repeat("0", 64)) // number 0, which no account has
	b.version = v.ID
	clean := func() error {
		b.close()
		return errors.Join(h.host.stop(h.kind.unit(0)), os.RemoveAll(sealedHome(h.dir, 0)), os.RemoveAll(sealedBoxDir(h.dir, 0)))
	}
	err := h.host.stop(h.kind.unit(0))
	if err == nil {
		err = os.RemoveAll(sealedHome(h.dir, 0))
	}
	if err == nil {
		err = h.launchBox(b, v)
	}
	h.turn.Unlock()
	if err == nil {
		err = b.untilReady()
	}
	return errors.Join(err, clean())
}

// errSealedStopped: somebody stopped the box while it started, which says nothing about its version.
var errSealedStopped = errors.New("it was stopped")

// untilReady waits for a box that was started. watchBox keeps the time limit.
func (b *sealedBox) untilReady() error {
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
			return errSealedStopped
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (h *sealedApp) bad(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.Bad, h.st.Newer = id, true
	_ = h.saveLocked()
}

// use makes v the version every copy runs and restarts those that run. It returns how many of those that were
// up did not come up again, and why the first did not.
func (h *sealedApp) use(v, prev *sealedVersion) (up, failed int, first, err error) {
	h.turn.Lock() // a start under way is seen below, with the version it took
	h.mu.Lock()
	was := h.st
	if h.st.Version == nil {
		h.st.On = true // installing it is asking for it
	}
	h.st.Version, h.st.Prev, h.st.Newer = v, prev, false
	if err := h.saveLocked(); err != nil {
		h.st.Version, h.st.Prev, h.st.On, h.st.Newer = was.Version, was.Prev, was.On, was.Newer
		h.shownLocked()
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
		h.step("Restarting each "+h.kind.Name, int64(done), int64(len(ran)))
		done++
		tried, err := true, h.stop(id)
		if err == nil {
			tried, err = h.comesUp(id)
		}
		if !wasUp || !tried || !h.onNow() || h.c.currentUser(id) == nil { // or it was switched off meanwhile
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

// comesUp starts an account's copy and waits until it is ready. tried is false when it was not started at all: its data
// was deleted, or something else than the version is in the way (start says what). A person who restarts it meanwhile only
// makes this wait for the next start.
func (h *sealedApp) comesUp(id string) (tried bool, err error) {
	for {
		b, err := h.startKnown(id, true)
		if b == nil {
			return false, err
		}
		if err := b.untilReady(); !errors.Is(err, errSealedStopped) {
			return true, err
		}
	}
}

// sealedSwitch moves everybody to v, and back to old when most do not start on it. One that does not start alone stays
// down instead: what is in one person's copy must not keep everybody from an update.
func (h *sealedApp) switchTo(v, old *sealedVersion) error {
	h.mu.Lock()
	gone := h.st.Prev
	h.mu.Unlock()
	up, failed, why, err := h.use(v, old)
	if err != nil {
		return err
	}
	if failed*2 > up && old != nil {
		_, _, _, back := h.use(old, gone)
		h.bad(v.ID)
		if back == nil {
			_ = os.RemoveAll(filepath.Join(sealedVersions(h.dir), v.ID))
		}
		go h.c.deliverNotification("update_failed", h.kind.Name+" was not updated", h.kind.Name+" "+v.Name+" did not start for most accounts, so Outpost went back to "+old.Name+".", "")
		return errors.Join(fmt.Errorf(h.kind.Name+" %s did not start for %s, so Outpost went back to %s: %w", v.Name, countOf(failed, "account"), old.Name, why), back)
	}
	h.wake.fire()
	h.step("Removing the version before last", 0, 0)
	if err := h.tidy(); err != nil {
		log.Printf(h.kind.Name+": %v", err) // the next update tries again
	}
	if failed > 0 {
		return fmt.Errorf(h.kind.Name+" is now %s, but it did not start for %s: %w", v.Name, countOf(failed, "account"), why)
	}
	return nil
}

// tidy removes the versions that are neither in use nor the one to go back to, also what an installation that was
// cut off left. Only for the holder of begin.
func (h *sealedApp) tidy() error {
	var first error
	for _, name := range h.unused() {
		if err := os.RemoveAll(filepath.Join(sealedVersions(h.dir), name)); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (h *sealedApp) unused() (names []string) {
	ents, _ := os.ReadDir(sealedVersions(h.dir))
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range ents {
		if v, p := h.st.Version, h.st.Prev; (v == nil || v.ID != e.Name()) && (p == nil || p.ID != e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// nightly looks for a new version once a night and installs it, unless that is switched off.
func (h *sealedApp) nightly(now time.Time) {
	tonight := time.Date(now.Year(), now.Month(), now.Day(), 2, 0, 0, 0, now.Location())
	h.mu.Lock()
	looked := !h.st.Checked.Before(tonight) && !h.st.Checked.After(now.Add(time.Hour)) // after: the clock was wrong then
	due := h.st.On && !h.st.NoAuto && h.st.Version != nil && !h.working && now.Hour() >= 2 && now.Hour() < 5 && !looked
	h.mu.Unlock()
	if !due || netguard.On() || h.c.restartSoon() {
		return
	}
	_, im, err := h.look(context.Background())
	if err != nil {
		return // shown in Settings; the next night tries again
	}
	h.mu.Lock()
	skip := !h.st.Newer || h.st.Bad == sealedID(im.Digest)
	h.mu.Unlock()
	if skip || !h.begin("Updating "+h.kind.Name) {
		return
	}
	if h.c.restartSoon() { // it began while this looked; from here on it waits for the update
		h.end(nil)
		return
	}
	go func() { h.end(h.install(context.Background())) }()
}
