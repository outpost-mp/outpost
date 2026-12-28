package main

// The time zone of a person's Hermes or OpenClaw. Without one a copy runs on UTC, whatever the controller's clock says,
// so in the evening it takes tomorrow for today and its schedules come hours off. Outpost's page leaves the browser's
// time zone in a cookie, which reaches the app's port as well; without it the controller's own counts.

import (
	"cmp"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const zoneCookie = "__Host-outpost_zone"

var zoneName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+){0,3}$`)

// zoneNow is what the zones are called whose old name some browsers still give (Chrome's list) and current files leave out.
var zoneNow = map[string]string{
	"Africa/Asmera": "Africa/Asmara", "America/Buenos_Aires": "America/Argentina/Buenos_Aires", "America/Catamarca": "America/Argentina/Catamarca",
	"America/Coral_Harbour": "America/Atikokan", "America/Cordoba": "America/Argentina/Cordoba", "America/Godthab": "America/Nuuk",
	"America/Indianapolis": "America/Indiana/Indianapolis", "America/Jujuy": "America/Argentina/Jujuy", "America/Louisville": "America/Kentucky/Louisville",
	"America/Mendoza": "America/Argentina/Mendoza", "Asia/Calcutta": "Asia/Kolkata", "Asia/Katmandu": "Asia/Kathmandu", "Asia/Rangoon": "Asia/Yangon",
	"Asia/Saigon": "Asia/Ho_Chi_Minh", "Atlantic/Faeroe": "Atlantic/Faroe", "Europe/Kiev": "Europe/Kyiv", "Pacific/Enderbury": "Pacific/Kanton",
	"Pacific/Ponape": "Pacific/Pohnpei", "Pacific/Truk": "Pacific/Chuuk",
}

// noteZone keeps the zone of the person who opens their copy. A copy that was started before the zone was known is
// restarted once with it. After that a new zone, as on a journey, counts from the next start: a restart ends what the
// copy is doing.
func (h *sealedApp) noteZone(uid string, r *http.Request) {
	k, err := r.Cookie(zoneCookie)
	if err != nil || len(k.Value) > 64 || !zoneName.MatchString(k.Value) || k.Value == "UTC" { // UTC is also what a browser says that hides the zone
		return
	}
	zone := cmp.Or(zoneNow[k.Value], k.Value)
	h.mu.Lock()
	if !h.st.On || h.st.Version == nil {
		h.mu.Unlock()
		return
	}
	a, err := h.accountLocked(uid)
	if err != nil || a.Zone == zone {
		h.mu.Unlock()
		return
	}
	first := a.Zone == ""
	a.Zone = zone
	_ = h.saveLocked() // the next visit tries again
	b, v := h.boxes[uid], h.st.Version
	again := first && b != nil && b.zoned && b.zone != h.zoneLocked(uid, v)
	h.mu.Unlock()
	if again {
		if err := h.stop(uid); err != nil {
			log.Printf(h.kind.Name+" did not stop: %v", explainErr(err))
		}
	}
}

// zoneFor is the zone that a box starts with, "" for UTC.
func (h *sealedApp) zoneFor(b *sealedBox, v *sealedVersion) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	b.zone, b.zoned = h.zoneLocked(b.uid, v), true
	return b.zone
}

func (h *sealedApp) zoneLocked(uid string, v *sealedVersion) string {
	if a := h.st.Accounts[uid]; a != nil {
		if z := h.knownZone(v, a.Zone); z != "" {
			return z
		}
	}
	return h.knownZone(v, controllerZone("/etc"))
}

// knownZone is name if the app's own files know that zone: programs silently take one they do not know for UTC.
func (h *sealedApp) knownZone(v *sealedVersion, name string) string {
	if !zoneName.MatchString(name) {
		return ""
	}
	r, err := os.OpenRoot(filepath.Join(sealedVersions(h.dir), v.ID, "rootfs"))
	if err != nil {
		return ""
	}
	defer r.Close()
	if fi, err := r.Stat(path.Join("usr/share/zoneinfo", name)); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return name
}

// controllerZone is the name of this machine's own time zone, "" when it has none to tell. etc is /etc.
func controllerZone(etc string) string {
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); zoneName.MatchString(tz) {
		return tz
	}
	if to, err := os.Readlink(filepath.Join(etc, "localtime")); err == nil {
		if _, name, ok := strings.Cut(filepath.ToSlash(to), "zoneinfo/"); ok {
			return name
		}
	}
	b, err := os.ReadFile(filepath.Join(etc, "timezone"))
	if err != nil {
		return "" // most systems have none
	}
	return strings.TrimSpace(string(b))
}
