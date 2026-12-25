package main

// A controller that moves: to another machine (a backup restored there, or the data folder copied), to another
// address or port on the same machine, or back in time (an older backup, a rolled-back snapshot, the old machine
// started again by mistake). Nothing here changes whom a node trusts: a node still goes by the certificate's
// fingerprint and the controller by the node's key. This file only keeps a node's identity through a second join,
// and tells the owner what cannot come back by itself.
//
//   - Joining again (handleJoin): a node that already belongs to this controller and runs the Add node command once
//     more, because the controller's address changed, keeps its record, with its settings, pools and history. It
//     proves that it is that node without sending its key (rejoinProof).
//   - where.json remembers the address, the machine and the starts of this data folder. It travels with a backup
//     and with a copied folder, so the first start somewhere else knows that it moved (noteMoves).
//   - Every start adds an id to the line of starts kept there, and tells it to the nodes. A node says which start it
//     last talked to; one this data does not know means the node has lived with a newer copy of it (sawLine).
//   - Notices (moveNotes) are shown at the top of the web UI to admins until dismissed, like the ones about damaged
//     files (recovered.go).

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// rejoinProof is what a node sends with a join code to keep the identity it has: a keyed hash, made with the hash of
// its key (which is all the controller stores), of the code and its id. The key itself is not sent, because a join
// code can come from a controller the node has never belonged to, which has no business learning it. The proof is
// worth nothing later: the code in it is used once.
//
// Both sides prove themselves. The controller answers with a proof of its own (keptProof), or the node takes a new
// identity: otherwise any controller could answer "you are the node you were", and the node would go to it with
// the key of its real controller. And both proofs name the fingerprint of the certificate the join code is for,
// so a controller cannot pass a node's proof on to the node's real controller and hand back the answer.
func rejoinProof(nodeKey, secret, nodeID, fingerprint string) string {
	return joinProofOf("outpost-rejoin", hashSecret("node", nodeKey), secret, nodeID, fingerprint)
}

// keptProof is the controller's answer to rejoinProof: it holds the hash of this node's key too.
func keptProof(nodeKey, secret, nodeID, fingerprint string) string {
	return joinProofOf("outpost-kept", hashSecret("node", nodeKey), secret, nodeID, fingerprint)
}

// joinProofOf: none of the parts can hold a ":" (a code and a fingerprint are hex, an id is letters, digits and "_"),
// so the message reads one way only.
func joinProofOf(what, keyHash, secret, nodeID, fingerprint string) string {
	m := hmac.New(sha256.New, []byte(keyHash))
	m.Write([]byte(what + ":" + secret + ":" + nodeID + ":" + strings.ToLower(fingerprint)))
	return hex.EncodeToString(m.Sum(nil))
}

// rejoinLocked returns the node a join request already is, or nil. With c.mu held, after the code was accepted.
func (c *Controller) rejoinLocked(req JoinRequest) *NodeRec {
	n := c.nodes[req.NodeID]
	if req.NodeID == "" || n == nil || n.KeyHash == "" || len(req.Proof) != 64 {
		return nil
	}
	if strings.ContainsAny(req.Secret+req.NodeID, ":") || !hmac.Equal([]byte(strings.ToLower(req.Proof)), []byte(joinProofOf("outpost-rejoin", n.KeyHash, req.Secret, n.ID, c.fingerprint))) {
		return nil
	}
	// A machine that was cloned with its node's data folder has the same key. While the node is connected, whatever
	// joins with its identity is not that node moving: it becomes a new node, as every second join did before.
	if c.peekLiveLocked(n.ID).conn != nil {
		return nil
	}
	return n
}

// restoredWhere says, after a restore, where the controller in the backup ran, so the same port and address can be
// given again: they are flags of the service, not part of the data.
func restoredWhere(dir string) string {
	var was whereFile
	if b, err := os.ReadFile(filepath.Join(dir, "where.json")); err != nil || json.Unmarshal(b, &was) != nil || was.Advertise == "" {
		return ""
	}
	return fmt.Sprintf("The controller in the backup ran on %s, listened on %s and gave nodes the address %s. To keep those here, pass --listen %s (and --advertise %s if this machine answers at that address). If that controller is still installed on the old machine, stop it for good there: sudo outpost uninstall controller", was.Host, was.Listen, was.Advertise, was.Listen, was.Advertise)
}

// ---- notices ----

type moveState struct {
	mu       sync.Mutex
	notes    []string        // shown until dismissed; the ones in where.json outlive a restart
	line     string          // this start's id
	known    map[string]bool // every start this data folder has seen, this one included
	told     map[string]bool // what was said once in this run (a node, an address)
	unknown  int             // notices about node keys nobody knows, so a stranger cannot fill the list
	certSeen string          // the certificate whose notice was dismissed in this run
	blind    bool            // where.json was not there, so no start but this one is known: nothing can be said about a node's
}

// whereFile is where.json. It is not secret and nothing depends on it: when it is missing or damaged the controller
// starts as if it had never moved.
type whereFile struct {
	Listen     string    `json:"listen"`
	Advertise  string    `json:"advertise"`
	Host       string    `json:"host"`
	Machine    string    `json:"machine,omitempty"` // a hash of the system's own id, where it has one
	OS         string    `json:"os"`
	Arch       string    `json:"arch"`
	At         time.Time `json:"at"`
	Auto       bool      `json:"auto,omitempty"`    // the address was worked out from this machine's network, not given with --advertise
	Starts     []string  `json:"starts"`            // ids of this data folder's starts, oldest first
	BlindUntil time.Time `json:"blind_until"`       // until then nothing is concluded from a start a node names: the list began without the starts before it
	Pending    []string  `json:"pending,omitempty"` // notices nobody has dismissed yet
}

const blindFor = 2 * time.Hour // a first start is not the time to doubt nodes; a node that stays away longer after where.json was lost gives one needless notice

const maxStarts = 400 // a node that was away for more restarts than this is taken for one that saw a newer copy

func (c *Controller) wherePath() string { return filepath.Join(c.dataDir, "where.json") }

// machineID tells one machine from another where the system keeps an id of its own (Linux). Hashed, so the file
// that goes into backups does not carry it.
func machineID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 16 {
			return hashSecret("machine", strings.TrimSpace(string(b)))[:16]
		}
	}
	return ""
}

// movedMachine reports whether was and now are different machines, as far as that can be known: by the system's id
// where both have one, otherwise by the host name.
func movedMachine(was, now whereFile) bool {
	if was.Host == "" {
		return false
	}
	if was.OS != now.OS || was.Arch != now.Arch {
		return true
	}
	if was.Machine != "" && now.Machine != "" {
		return was.Machine != now.Machine
	}
	return was.Host != now.Host
}

// noteMoves runs once at the start, after the nodes are loaded: it compares where this data folder last ran with
// where it runs now, says what follows from a difference, and saves the new place.
func (c *Controller) noteMoves() {
	now := whereFile{Listen: c.listen, Advertise: c.advertise, Auto: c.advertiseAuto, OS: runtime.GOOS, Arch: runtime.GOARCH, Machine: machineID(), At: time.Now()}
	now.Host, _ = os.Hostname()
	if inContainer() {
		now.Host, now.Machine = containerHost, ""
	}
	var was whereFile
	if b, err := os.ReadFile(c.wherePath()); err == nil {
		_ = json.Unmarshal(b, &was)
	}
	c.mu.Lock()
	nodes := 0
	for _, n := range c.nodes {
		if !n.Local {
			nodes++
		}
	}
	c.mu.Unlock()

	m := &c.move
	m.mu.Lock()
	now.BlindUntil = was.BlindUntil
	if len(was.Starts) == 0 {
		// No record of earlier starts (a first start, or where.json was lost): a node may name any of them, in
		// this run and for a while after it, until every node that was away has been back.
		now.BlindUntil = time.Now().Add(blindFor)
	}
	m.known, m.told, m.blind = map[string]bool{}, map[string]bool{}, time.Now().Before(now.BlindUntil)
	for _, id := range was.Starts {
		m.known[id] = true
	}
	m.line = randHex(8)
	m.known[m.line] = true
	now.Starts = append(append([]string{}, was.Starts...), m.line)
	if over := len(now.Starts) - maxStarts; over > 0 {
		now.Starts = now.Starts[over:]
	}
	m.notes = append(m.notes, was.Pending...)
	m.mu.Unlock()

	moved := movedMachine(was, now)
	if moved {
		msg := fmt.Sprintf("This controller's data last ran on another machine (%s). If the controller there is still installed, stop it for good (on that machine: sudo outpost uninstall controller), or both will run saved tasks, send notifications and write backups.", was.Host)
		if was.OS != now.OS || was.Arch != now.Arch {
			msg += fmt.Sprintf(" That machine was %s/%s and this one is %s/%s: folders in Settings (backups, models on the network) may not exist here.", was.OS, was.Arch, now.OS, now.Arch)
		}
		c.noteMove(msg)
	}
	if now.Auto && !moved && sameMachineAddress(was.Advertise, now.Advertise) {
		// The address was worked out from the network, and came out differently this time although the old one is
		// still this machine's (another interface listed first, or no network yet at the start): nodes still
		// find the controller. The old one stays on record, so a real change is still seen later.
		now.Advertise = was.Advertise
	}
	if was.Advertise != "" && was.Advertise != now.Advertise && nodes > 0 {
		c.dropNotes("The address nodes are given") // an earlier change is no longer the news
		c.noteMove(fmt.Sprintf("The address nodes are given changed from %s to %s. Nodes that joined at the old address go on looking for the controller there. If it no longer leads here, run on each node: outpost repin --controller %s (or the Add node command again: the node keeps its name, settings and pools).", was.Advertise, now.Advertise, now.Advertise))
	} else if moved && nodes > 0 {
		c.noteMove(fmt.Sprintf("Nodes find this controller again by themselves if %s still leads here. A node that stays offline needs, once: outpost repin --controller %s", now.Advertise, now.Advertise))
	}
	if !c.saveWhere(&now) {
		// A start that is on no record must not be told to nodes: the next start would take them for nodes that
		// have been with another copy.
		m.mu.Lock()
		m.line = ""
		m.mu.Unlock()
	}
}

// sameMachineAddress reports whether the address worked out now is no reason to say that the address changed: the
// port is the same, and the old host is still one of this machine's addresses, or the new one is only the stand-in
// for a machine without a network (127.0.0.1).
func sameMachineAddress(was, now string) bool {
	hostPort := func(s string) (string, string) {
		h, p, _ := net.SplitHostPort(strings.TrimPrefix(s, "https://"))
		return h, p
	}
	wh, wp := hostPort(was)
	nh, np := hostPort(now)
	if wh == "" || nh == "" || wp != np {
		return false
	}
	if nh == "127.0.0.1" {
		return true
	}
	for _, ip := range localIPs() {
		if ip.String() == wh {
			return true
		}
	}
	return false
}

// dropNotes takes the notices that begin with prefix off the list.
func (c *Controller) dropNotes(prefix string) {
	c.move.mu.Lock()
	defer c.move.mu.Unlock()
	c.move.notes = slices.DeleteFunc(c.move.notes, func(n string) bool { return strings.HasPrefix(n, prefix) })
}

// saveWhere writes where.json with the notices that are still to be read, and reports whether it is on disk. A nil w
// keeps what the file says.
func (c *Controller) saveWhere(w *whereFile) bool {
	whereMu.Lock()
	defer whereMu.Unlock()
	var cur whereFile
	if w != nil {
		cur = *w
	} else if b, err := os.ReadFile(c.wherePath()); err != nil || json.Unmarshal(b, &cur) != nil {
		return false
	}
	c.move.mu.Lock()
	cur.Pending = nil
	for _, n := range c.move.notes {
		if !strings.HasPrefix(n, unknownNodeNote) {
			cur.Pending = append(cur.Pending, n) // a node with an unknown key is found again by the next start, the others are not
		}
	}
	c.move.mu.Unlock()
	b, _ := json.MarshalIndent(cur, "", "  ")
	if err := writeFileAtomic(c.wherePath(), b, 0o600); err != nil {
		log.Printf("where.json could not be saved: %v", explainErr(err))
		return false
	}
	return true
}

var whereMu sync.Mutex // one writer of where.json at a time

func (c *Controller) noteMove(msg string) {
	log.Printf("notice: %s", msg)
	c.move.mu.Lock()
	defer c.move.mu.Unlock()
	if len(c.move.notes) < 30 && !slices.Contains(c.move.notes, msg) {
		c.move.notes = append(c.move.notes, msg)
	}
}

// moveNotesLocked is the notices for /api/state, with c.mu held (c.move.mu is only ever taken after it).
func (c *Controller) moveNotesLocked() []string {
	cert, fp := c.certExpiryLocked(time.Now())
	c.move.mu.Lock()
	defer c.move.mu.Unlock()
	out := append([]string{}, c.move.notes...)
	if cert != "" && c.move.certSeen != certSeenKey(fp, cert) {
		out = append(out, cert)
	}
	return out
}

func (c *Controller) dismissMoveNotes() {
	c.mu.Lock()
	cert, fp := c.certExpiryLocked(time.Now())
	c.mu.Unlock()
	c.move.mu.Lock()
	had := len(c.move.notes) > 0
	c.move.notes = nil
	c.move.unknown = 0 // the few notices about unknown node keys were read: a node that turns up later is said too
	if cert != "" {
		// Only the notice that was on the page: "expires on" dismissed does not hide "expired" later, and the
		// next certificate is said again.
		c.move.certSeen = certSeenKey(fp, cert)
	}
	c.move.mu.Unlock()
	if had {
		c.saveWhere(nil)
	}
}

// once reports whether key is said for the first time in this run.
func (m *moveState) once(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.told == nil {
		m.told = map[string]bool{}
	}
	if m.told[key] {
		return false
	}
	m.told[key] = true
	return true
}

// ---- the line of starts ----

func (c *Controller) startLine() string {
	c.move.mu.Lock()
	defer c.move.mu.Unlock()
	return c.move.line
}

// sawLine takes the start a node says it last talked to. One that this data folder does not know was a start of a
// newer copy of it: a backup was restored here that is older than what the node has seen, a snapshot was rolled
// back, or the controller this one was copied from is still running and the node moved between the two. The node is
// served as usual, since nothing tells which copy the owner means to keep; the owner is told.
func (c *Controller) sawLine(nodeID, name, saw string) {
	c.move.mu.Lock()
	known := saw == "" || c.move.blind || c.move.known == nil || c.move.known[saw]
	c.move.mu.Unlock()
	if known || !c.move.once("line:"+nodeID) {
		return
	}
	c.recordNodeEvent(nodeID, "note", "Was last connected to another copy of this controller", "")
	c.noteMove(fmt.Sprintf("Node %s was last connected to another copy of this controller's data, one this copy has no record of: an older backup was restored here, a snapshot was rolled back, or a second copy is running somewhere and the node moved between the two. What changed on the other copy is not known here (chats, settings, nodes added or removed, programs installed on nodes). If this is the copy to keep, make sure the other one is stopped; if not, stop this controller.", name))
	c.saveWhere(nil)
}

// ---- node keys nobody knows ----

const unknownNodeNote = "A node at"

// noteUnknownNode says once per address that a node keeps coming with a key this controller does not have. That is
// what a node looks like that joined after the backup this controller was restored from, and nothing else in the
// web UI shows it. Anybody on the network can cause it, so only a few are kept and only the address is shown.
func (c *Controller) noteUnknownNode(remote string) {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	c.move.mu.Lock()
	if c.move.told == nil {
		c.move.told = map[string]bool{}
	}
	if c.move.unknown >= 5 || c.move.told["key:"+host] { // the limit first: nothing is remembered about the addresses after it
		c.move.mu.Unlock()
		return
	}
	c.move.told["key:"+host] = true
	c.move.unknown++
	c.move.mu.Unlock()
	c.noteMove(fmt.Sprintf(unknownNodeNote+" %s keeps connecting with a key this controller does not know. It was removed here, or it joined after the backup this controller was restored from. To use it, run the Add node command on it again.", host))
}

// ---- the certificate's end ----

const certWarnDays = 30

func certSeenKey(fp, note string) string {
	return fmt.Sprint(fp, "/", strings.Contains(note, "expired on"))
}

// certExpiryNote is what to say about a certificate that ends soon or has ended, or "".
func certExpiryNote(x *x509.Certificate, now time.Time) string {
	left := x.NotAfter.Sub(now)
	if left > certWarnDays*24*time.Hour {
		return ""
	}
	day := x.NotAfter.Format("2 January 2006")
	own := x.Subject.String() != x.Issuer.String()
	switch {
	case left <= 0 && own:
		return "The HTTPS certificate expired on " + day + ". Browsers and API clients that check it refuse the web UI; nodes keep working, because they go by its fingerprint. Put in a new one under Settings, Security and tokens, HTTPS certificate."
	case left <= 0:
		return "The controller's own HTTPS certificate expired on " + day + ". Nodes keep working, because they go by its fingerprint; browsers show their warning again."
	case own:
		return fmt.Sprintf("The HTTPS certificate expires on %s (in %d days). After that, browsers and API clients that check it refuse the web UI; nodes keep working. Put in a new one under Settings, Security and tokens, HTTPS certificate.", day, int(left.Hours()/24))
	}
	return ""
}

// certExpiry is the notice about the certificate in use, if it is due one, and that certificate's fingerprint. It
// is worked out when asked, so it goes away with a new certificate and comes without a restart.
func (c *Controller) certExpiryLocked(now time.Time) (note, fp string) {
	var leaf []byte
	if len(c.cert.Certificate) > 0 {
		leaf = c.cert.Certificate[0]
	}
	fp = c.fingerprint
	if x, err := x509.ParseCertificate(leaf); err == nil {
		note = certExpiryNote(x, now)
	}
	return note, fp
}
