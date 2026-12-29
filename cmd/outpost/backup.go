package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"outpost/internal/platform"
	"outpost/internal/store"
)

// backupKeep is how many scheduled backups are kept per controller.
const backupKeep = 7

// backupCheck is the result of checking the newest scheduled backup.
type backupCheck struct {
	File     string    `json:"file"`
	At       time.Time `json:"at"`
	Files    int       `json:"files"`
	Verified bool      `json:"verified"`
	Error    string    `json:"error,omitempty"`
}

// runRestore is `outpost install controller --restore FILE`.
//
// A controller service it had to stop is started again when the restore changed nothing (a wrong passphrase, a damaged
// backup). After one that stopped partway the exact command to do it is printed. With noService (--no-service) the
// restore is the only step, so it also starts the service after one that worked; otherwise the installer does.
//
// With partial (--partial) a damaged backup is restored as far as it can be read.
func runRestore(file, dir string, force, noService, partial bool) (err error) {
	for _, f := range []string{"admin.json", "users.json", "nodes.json", "settings.json", "secret.key", "chats", "projects", "tasks"} { // any of them: the rest may be what was damaged
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil && !force {
			return fmt.Errorf("%s already holds a controller; restore is for a fresh machine (add --force to overwrite)", dir)
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	pass := os.Getenv("OUTPOST_BACKUP_PASSPHRASE")
	if pass == "" {
		pass = readPassword("Backup passphrase: ")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	aside := ""
	if force {
		// A dropped SSH connection between the stop and the start would leave the controller stopped. For the rest of
		// the command: the install that this is part of starts the service at its end.
		signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	}
	if force && stopControllerService() { // a running controller would write its old state back over the restore
		defer func() {
			switch {
			case err != nil && aside != "":
				fmt.Println("The outpost-controller service was stopped for the restore and has not been started, because the restore stopped partway. Once the data is right: sudo systemctl start outpost-controller")
			case err != nil || noService:
				startAfterRestore()
			}
		}()
	}
	if _, err := os.Stat(filepath.Join(dir, "controller.lock")); err == nil {
		// A controller that is run by hand (no service to stop) would write its old state back over the restore.
		free, err := platform.LockFile(filepath.Join(dir, "controller.lock"), 2*time.Second)
		if errors.Is(err, platform.ErrLocked) {
			return fmt.Errorf("a controller is running on %s: stop it first, then restore", dir)
		}
		if err == nil {
			free() // not held through the restore: Windows cannot move a file that is open
		} // not held through the restore: Windows cannot move a file that is open
	}
	restore := restoreStaged
	if partial {
		restore = store.RestoreStagedPartial
	}
	n, aside, err := restore(f, dir, pass, checkBackupSchema)
	var damaged *store.DamagedBackup
	if errors.As(err, &damaged) {
		if n == 0 {
			if !partial && damaged.Files > 0 {
				return fmt.Errorf("%w. Nothing was changed. Without another copy, add --partial to restore the files before the damage", err)
			}
			return err
		}
		err = nil // what there was is in place
	}
	if err != nil {
		if aside != "" {
			return fmt.Errorf("%w (the restore stopped partway; what it had already replaced is in %s)", err, aside)
		}
		return err
	}
	fmt.Printf("Restored %d files into %s. Nodes reconnect on their own if this machine has the old one's address (their keys and the TLS certificate are unchanged); otherwise run on each node: outpost repin --controller https://THIS-MACHINE:PORT (or the Add node command again; the node stays the node it was).\n", n, dir)
	if w := restoredWhere(dir); w != "" {
		fmt.Println(w)
	}
	if damaged != nil {
		fmt.Printf("This is NOT everything: the backup is damaged or cut off after %s. Whatever comes after that in it (accounts, keys and settings are first, then chats, projects, tasks) is missing. Look through the web UI before you go on working, and keep the backup file.\n", damaged.Last)
	}
	if aside != "" {
		fmt.Printf("What was there before is kept in %s (delete it once you are happy with the restore).\n", aside)
	}
	return nil
}

// startAfterRestore starts the controller service that a --no-service restore stopped, or says how.
func startAfterRestore() {
	if out, err := exec.Command("systemctl", "start", "outpost-controller").CombinedOutput(); err != nil {
		fmt.Printf("The outpost-controller service was stopped for the restore and could not be started again (%v: %s). Start it with: sudo systemctl start outpost-controller\n", err, strings.TrimSpace(string(out)))
		return
	}
	fmt.Println("The outpost-controller service was stopped for the restore and has been started again.")
}

// ---- web ----

func (c *Controller) handleBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Passphrase string `json:"passphrase"`
		Big        bool   `json:"include_large"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if len(req.Passphrase) < 8 {
		writeJSON(w, 400, map[string]string{"error": "the passphrase needs 8 or more characters"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+backupName()+`"`)
	c.flushState() // the latest node list, sessions and tokens (asyncwrite.go)
	err := writeBackup(w, c.dataDir, req.Passphrase, req.Big)
	var part *store.IncompleteBackup
	if errors.As(err, &part) {
		c.noteRecovered("The backup downloaded at " + time.Now().Format("15:04") + ": " + err.Error() + ".")
		return
	}
	if err != nil {
		log.Printf("the backup download was cut off: %v", explainErr(err))
		// The headers have gone out: cut the connection so the download fails
		// in the browser instead of ending as a complete-looking file that
		// cannot be restored.
		panic(http.ErrAbortHandler)
	}
}

func backupName() string { return "outpost-backup-" + time.Now().Format("20060102-150405") + ".opb" }

// handleBackupSchedule saves the nightly-copy settings. The passphrase is kept
// encrypted with secret.key (so it is only as safe as the controller itself).
func (c *Controller) handleBackupSchedule(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled    bool   `json:"enabled"`
		Dir        string `json:"dir"`
		Passphrase string `json:"passphrase"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	req.Dir = strings.TrimSpace(req.Dir)
	if req.Enabled {
		if req.Dir == "" || !filepath.IsAbs(req.Dir) {
			writeJSON(w, 400, map[string]string{"error": "give the full path of a folder on the controller, e.g. /mnt/nas/outpost"})
			return
		}
		if err := backupDirWritable(req.Dir); err != nil {
			writeJSON(w, 400, map[string]string{"error": confinedHint(err, req.Dir)})
			return
		}
	}
	enc, anew := "", false
	if req.Passphrase != "" {
		if len(req.Passphrase) < 8 {
			writeJSON(w, 400, map[string]string{"error": "the passphrase needs 8 or more characters"})
			return
		}
		var err error
		if enc, err = c.encrypt(req.Passphrase); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		c.mu.Lock()
		was := c.settings.BackupPassEnc
		c.mu.Unlock()
		old, err := c.decrypt(was)
		anew = was != "" && (err != nil || old != req.Passphrase)
	}
	code := 500
	err := c.saveSettings(func(s *Settings) error {
		if enc != "" {
			s.BackupPassEnc = enc
		}
		if req.Enabled && s.BackupPassEnc == "" {
			code = 400
			return errors.New("set a passphrase for the scheduled backups")
		}
		s.BackupEnabled, s.BackupDir = req.Enabled, req.Dir
		s.BackupAnew = s.BackupAnew || anew // the copies there open only with the passphrase before
		return nil
	}, nil)
	if err != nil {
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	if req.Enabled {
		go c.scheduledBackup() // the first copy now (if none is recent, or the passphrase is another one), not up to an hour later
	}
	writeJSON(w, 200, c.settingsView())
}

// backupCopy is the name of a scheduled backup: when it was made and, since two controllers may share a folder, by which
// one. Copies made before the names carried that have only the time.
var backupCopy = regexp.MustCompile(`^outpost-backup-(\d{8}-\d{6})(?:-([0-9a-f]{8}))?\.opb$`)

// backupTime is when a backup was made by this controller's own clock, from its name (the date of the file is that of
// the disk's server when the folder is a network share).
func backupTime(path string) (time.Time, bool) {
	m := backupCopy.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("20060102-150405", m[1], time.Local)
	return t, err == nil
}

// backupOwner is what marks this controller's copies, from secret.key: a restored or moved controller keeps it.
func (c *Controller) backupOwner() (string, error) {
	k, err := c.secretKey()
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(append([]byte("outpost backup owner\x00"), k...))
	return hex.EncodeToString(h[:4]), nil
}

// ownBackups are the copies in dir that this controller made, oldest first: those with its mark, and of those without one
// the ones that older(path) says are its own. Other files are left alone.
func ownBackups(dir, owner string, older func(string) bool) []string {
	all, _ := filepath.Glob(filepath.Join(dir, "outpost-backup-*.opb"))
	var own []string
	for _, p := range all {
		if m := backupCopy.FindStringSubmatch(filepath.Base(p)); m != nil && (m[2] == owner || m[2] == "" && older(p)) {
			own = append(own, p)
		}
	}
	sort.Strings(own) // the time comes first in the name
	return own
}

// madeHere reports whether a copy without a mark holds this controller's secret.key. One that does not open with the
// passphrase counts as somebody else's: it may be, and it is not removed.
func (c *Controller) madeHere(path, pass string) bool {
	k, err := c.secretKey()
	if err != nil {
		return false
	}
	got, err := store.ReadBackupEntry(path, pass, "secret.key")
	return err == nil && bytes.Equal(got, k)
}

func fromFuture(path string) bool {
	t, ok := backupTime(path)
	return ok && time.Until(t) > 24*time.Hour
}

// newestBackup is the copy that makes another one unnecessary now, "" without one. A name from the future (the clock was
// ahead) does not count, or no backup would be made until then; an hour or two is a time zone or summer time.
func newestBackup(files []string, now time.Time) string {
	for i := len(files) - 1; i >= 0; i-- {
		if t, ok := backupTime(files[i]); ok && !isDue(t, now, 23*time.Hour) {
			return files[i]
		}
	}
	return ""
}

// backupPart is the name of a scheduled backup that is being written.
var backupPart = regexp.MustCompile(`^outpost-backup-\d{8}-\d{6}(-[0-9a-f]{8})?\.opb\.part$`)

// partLeftAfter is how long nothing was written to a part file that is taken for a leftover.
const partLeftAfter = 12 * time.Hour

// dropOldParts removes the part files in dir that a controller left when it ended in the middle of a backup. Another
// controller may keep its backups in the same folder, so one that was written to lately stays. fresh is the part file
// just made: its date is what the disk's own clock says now, which on a network share is not this machine's.
func dropOldParts(dir string, fresh *os.File) {
	now, err := fresh.Stat()
	if err != nil {
		return
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if !e.Type().IsRegular() || !backupPart.MatchString(e.Name()) {
			continue
		}
		st, err := e.Info()
		if err != nil || now.ModTime().Sub(st.ModTime()) < partLeftAfter {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			log.Printf("backup: removed %s, left by a backup that was cut off", e.Name())
		}
	}
}

// runScheduledBackup writes one backup now if the schedule is on and the
// newest copy is over a day old; it keeps the last backupKeep copies. Older copies go only once the new one has been
// read back: one that cannot be is set aside as .failed, and the next run tries again.
func (c *Controller) runScheduledBackup() error {
	c.mu.Lock()
	on, dir, enc, anew := c.settings.BackupEnabled, c.settings.BackupDir, c.settings.BackupPassEnc, c.settings.BackupAnew
	c.mu.Unlock()
	if !on || dir == "" {
		return nil
	}
	if err := backupDirAwaitsMount(dir); err != nil {
		return err
	}
	owner, err := c.backupOwner()
	if err != nil {
		return err
	}
	c.mu.Lock()
	known, saved := c.lastBackup != nil && c.lastBackup.Verified, c.settings.LastBackup
	c.mu.Unlock()
	if !anew {
		// A copy without a mark stands for today's only if the settings say this controller made it.
		recorded := func(p string) bool { return saved != nil && saved.File == filepath.Base(p) }
		if newest := newestBackup(ownBackups(dir, owner, recorded), time.Now()); newest != "" {
			if !known { // after a restart: check the newest copy once, so Settings can say it is good
				if pass, err := c.decrypt(enc); err == nil && pass != "" {
					without := ""
					if saved != nil && saved.Verified && saved.File == filepath.Base(newest) {
						without = saved.Error // reading it back does not show what it was made without
					}
					c.checkBackup(newest, pass, without)
				}
			}
			return nil
		}
	}
	pass, err := c.decrypt(enc)
	if err != nil || pass == "" {
		return errors.New("scheduled backup: passphrase unreadable")
	}
	path := filepath.Join(dir, strings.TrimSuffix(backupName(), ".opb")+"-"+owner+".opb")
	f, err := os.Create(path + ".part")
	if err != nil {
		return err
	}
	dropOldParts(dir, f)
	c.flushState()
	err = writeBackup(f, c.dataDir, pass, false)
	var part *store.IncompleteBackup
	if errors.As(err, &part) {
		err = nil
	}
	if err == nil {
		err = store.Flush(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path + ".part")
		return err
	}
	without := ""
	if part != nil {
		without = part.Error()
	}
	failed, _ := filepath.Glob(filepath.Join(dir, "outpost-backup-*-"+owner+".opb.failed"))
	// Read back under the .part name: a copy gets a backup's name only once it is known to be one, also when the
	// controller ends in the middle of the check.
	bc := readBackBackup(path+".part", pass, without)
	as := path
	if !bc.Verified {
		as += ".failed"
	}
	if err := os.Rename(path+".part", as); err != nil {
		os.Remove(path + ".part")
		return err
	}
	for _, p := range failed { // one is enough to look at
		if p != as { // names have whole seconds: a second failure within one has just taken the older one's name
			os.Remove(p)
		}
	}
	bc.File = filepath.Base(as)
	c.recordBackup(bc)
	if !bc.Verified {
		return nil
	}
	log.Printf("backup: wrote %s", path)
	c.mu.Lock()
	if c.settings.BackupAnew && c.settings.BackupPassEnc == enc { // else it was changed again meanwhile
		c.settings.BackupAnew = false
		c.saveSettingsKeptLocked()
	}
	c.mu.Unlock()
	files := ownBackups(dir, owner, func(p string) bool { return c.madeHere(p, pass) })
	keep := backupKeep
	if !c.clk.settled(time.Now()) {
		keep *= 2 // the names sort by a clock that may be wrong: the good copies could be the ones that go
	} else if part != nil && len(part.Files) > 0 { // links stay as they are, and no older copy has more of them
		keep *= 2 // the older ones may be the last that hold what is missing in this one
	} else { // names from the future sort last but are older than the copy just made
		sort.SliceStable(files, func(i, j int) bool { return fromFuture(files[i]) && !fromFuture(files[j]) })
	}
	for len(files) > keep {
		os.Remove(files[0])
		files = files[1:]
	}
	return nil
}

// checkBackup reads back a backup and records the result for Settings; a failure is also sent as a notification.
// without says what the backup was made without ("": nothing). It is recorded together with the check: a good result in
// between made the same problem news again every night.
func (c *Controller) checkBackup(path, pass, without string) {
	c.recordBackup(readBackBackup(path, pass, without))
}

// unreadable begins the error of a copy that cannot be read back.
const unreadable = "could not be read back: "

// readBackBackup is the check of one backup file.
func readBackBackup(path, pass, without string) *backupCheck {
	n, err := verifyBackup(path, pass)
	bc := &backupCheck{File: filepath.Base(path), At: time.Now(), Files: n, Verified: err == nil}
	if err != nil {
		bc.Error = unreadable + explainErr(err)
		log.Printf("backup: %s failed its check: %v", path, explainErr(err))
	} else {
		log.Printf("backup: %s verified (%d files)", path, n)
		if without != "" {
			bc.Error = without
			log.Printf("backup: %s: %s", path, without)
		}
	}
	return bc
}

// recordBackup keeps the result for Settings and sends a notification when a
// backup fails, once per distinct failure (the loop retries every hour), also
// across a restart: the settings remember the last result.
func (c *Controller) recordBackup(bc *backupCheck) {
	c.mu.Lock()
	prev := c.lastBackup
	if prev == nil {
		prev = c.settings.LastBackup
	}
	c.lastBackup = bc
	if old := c.settings.LastBackup; old == nil || old.File != bc.File || old.Verified != bc.Verified || old.Error != bc.Error {
		c.settings.LastBackup = bc
		c.saveSettingsKeptLocked()
	}
	c.mu.Unlock()
	// Every retry of a disk that damages copies fails at another place: that is one failure, told once.
	same := prev != nil && (prev.Error == bc.Error || strings.HasPrefix(prev.Error, unreadable) && strings.HasPrefix(bc.Error, unreadable))
	if bc.Error != "" && !same {
		what := "The nightly backup"
		if bc.File != "" {
			what = bc.File
		}
		go c.deliverNotification("backup_failed", "Backup failed", what+": "+bc.Error, "")
	}
}

// backupMu keeps the hourly loop and a schedule change from writing at once.
var backupMu sync.Mutex

func (c *Controller) scheduledBackup() {
	backupMu.Lock()
	defer backupMu.Unlock()
	if err := c.runScheduledBackup(); err != nil {
		log.Printf("the scheduled backup was not made: %v", explainErr(err))
		c.recordBackup(&backupCheck{At: time.Now(), Error: explainErr(err)})
	}
}

func (c *Controller) backupLoop() {
	for {
		c.scheduledBackup()
		time.Sleep(time.Hour)
	}
}

// stopControllerService stops a running outpost-controller service before its data folder is written to (a restore,
// a password reset). Elsewhere than Linux with systemd, or without such a service, it does nothing. The caller starts
// it again when this returned true.
func stopControllerService() bool {
	if !controllerServiceRuns() {
		return false // not running (or no such service): nothing to stop, nothing to start again
	}
	if out, err := exec.Command("systemctl", "stop", "outpost-controller").CombinedOutput(); err != nil {
		log.Printf("could not stop outpost-controller (%v: %s); stop the controller yourself first if it runs", explainErr(err), strings.TrimSpace(string(out)))
		return false
	}
	return true
}

// saveStateBeforeUpdate copies the controller's small state files (settings, accounts, tokens, node list...)
// into agent/state-before-<version>/ before an update is installed, keeping the last two, so that a bad update
// that rewrote them in a newer shape can be undone by hand (docs/operations.md). An error stops the update.
func (c *Controller) saveStateBeforeUpdate(version string) error {
	c.flushState()
	return c.copyStateFiles(version)
}

// copyStateFiles makes the copy of saveStateBeforeUpdate from what is on the disk.
func (c *Controller) copyStateFiles(version string) error {
	items, err := backupItems(c.dataDir, false)
	if err != nil {
		return err
	}
	dst := filepath.Join(c.agentDir(), "state-before-"+version)
	tmp := dst + ".part"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	for _, name := range items {
		fi, err := os.Lstat(filepath.Join(c.dataDir, name))
		if err != nil || !fi.Mode().IsRegular() {
			continue // folders (chats, projects...) are not copied here: a new version adds to them, it does not reshape them
		}
		if err := copyFile(filepath.Join(c.dataDir, name), filepath.Join(tmp, name), 0o600); err != nil {
			os.RemoveAll(tmp)
			return fmt.Errorf("copying %s before the update: %w", name, err)
		}
	}
	os.RemoveAll(dst)
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	ents, _ := os.ReadDir(c.agentDir())
	var olds []string
	for _, e := range ents {
		if e.IsDir() && strings.HasPrefix(e.Name(), "state-before-") && e.Name() != "state-before-"+version {
			olds = append(olds, e.Name())
		}
	}
	sort.Slice(olds, func(i, j int) bool {
		return compareVersions(strings.TrimPrefix(olds[i], "state-before-"), strings.TrimPrefix(olds[j], "state-before-")) < 0
	})
	for len(olds) > 1 {
		os.RemoveAll(filepath.Join(c.agentDir(), olds[0]))
		olds = olds[1:]
	}
	return nil
}

// backupDirWritable makes the folder and proves a file can be created in it, so a folder the confined
// service may not write is refused when it is saved, not at 3 in the morning.
func backupDirWritable(dir string) error {
	if err := backupDirAwaitsMount(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".outpost-write-check-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

func controllerServiceRuns() bool {
	return runtime.GOOS == "linux" && exec.Command("systemctl", "is-active", "--quiet", "outpost-controller").Run() == nil
}
