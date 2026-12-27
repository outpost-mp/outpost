package main

// SSH servers: other machines an admin's chat (or `outpost ssh`) may run a command on over SSH.
//
// Rules, all enforced here:
//   - Admins only. The connection is made by the controller; a node never sees a login.
//   - Logins (a key pair Outpost makes per server, or a password) are stored encrypted in ssh_servers.json and are
//     never sent back to the browser.
//   - The host key is pinned. Nothing is sent to a server (no login either) until an admin has trusted the key it
//     showed, and a different key later blocks the server until an admin trusts the new one.
//   - One command per call, no terminal, no forwarding, a time limit and an output cap.
//
// The chat tool that uses this (every command asks on a card first) is in ssh_chat.go. See docs/chat-and-api.md.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"outpost/internal/netguard"
)

const (
	maxSSHServers     = 50
	sshAuthKey        = "key"
	sshAuthPassword   = "password"
	sshDialTimeout    = 15 * time.Second
	sshDefaultTimeout = 60 * time.Second
	sshMaxTimeout     = 10 * time.Minute
	sshMaxCommand     = 2000      // characters: the whole command must fit on the approval card
	sshMaxLines       = 20        // lines of a command, for the same reason
	sshMaxOutput      = 256 << 10 // bytes kept of each of stdout and stderr
	sshMaxParallel    = 4
)

type SSHServer struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Host        string    `json:"host"`
	Port        int       `json:"port"`
	User        string    `json:"user"`
	Auth        string    `json:"auth"`                   // key | password
	KeyEnc      string    `json:"key_enc,omitempty"`      // the private key (OpenSSH PEM), encrypted
	PublicKey   string    `json:"public_key,omitempty"`   // the authorized_keys line for it
	PasswordEnc string    `json:"password_enc,omitempty"` // encrypted
	HostKey     string    `json:"host_key,omitempty"`     // pinned: an authorized_keys-style line; empty = not trusted yet
	Pending     string    `json:"pending,omitempty"`      // the key the server showed last, waiting for an admin to trust it
	NoChat      bool      `json:"no_chat,omitempty"`      // chats may not use it (the command line still may)
	Tested      time.Time `json:"tested,omitzero"`
	Error       string    `json:"error,omitempty"` // why the last test or scan failed
}

type sshStore struct {
	mu     sync.Mutex // a leaf lock: nothing else is taken while it is held
	loaded bool
	items  []*SSHServer
	sem    chan struct{}
	// dial is replaced by tests; nil means a guarded TCP dial.
	dial func(ctx context.Context, addr string) (net.Conn, error)
}

func (c *Controller) sshPath() string { return filepath.Join(c.dataDir, "ssh_servers.json") }

func (c *Controller) sshLoadLocked() {
	if c.sshs.loaded {
		return
	}
	c.sshs.loaded = true
	_ = c.loadList("SSH servers", c.sshPath(), "", decodeList(&c.sshs.items))
}

func (c *Controller) sshSaveLocked() error {
	b, _ := json.MarshalIndent(c.sshs.items, "", "  ")
	return writeFileAtomicTwice(c.sshPath(), b, 0o600)
}

// sshByID returns a copy.
func (c *Controller) sshByID(id string) *SSHServer {
	c.sshs.mu.Lock()
	defer c.sshs.mu.Unlock()
	c.sshLoadLocked()
	for _, s := range c.sshs.items {
		if s.ID == id {
			cp := *s
			return &cp
		}
	}
	return nil
}

// sshByName finds a server by its exact name (case does not matter) or id; never by a part of the name.
func (c *Controller) sshByName(name string) *SSHServer {
	name = strings.ToLower(strings.TrimSpace(name))
	c.sshs.mu.Lock()
	defer c.sshs.mu.Unlock()
	c.sshLoadLocked()
	for _, s := range c.sshs.items {
		if s.Name == name || s.ID == name {
			cp := *s
			return &cp
		}
	}
	return nil
}

// sshUpdate changes one server under the lock and saves; false when it is gone.
func (c *Controller) sshUpdate(id string, f func(*SSHServer)) (*SSHServer, error) {
	c.sshs.mu.Lock()
	defer c.sshs.mu.Unlock()
	c.sshLoadLocked()
	for _, s := range c.sshs.items {
		if s.ID == id {
			f(s)
			cp := *s
			return &cp, c.sshSaveLocked()
		}
	}
	return nil, nil
}

// sshChatNames are the servers a chat may use right now: trusted host key, and not switched off for chats.
func (c *Controller) sshChatNames() []string {
	c.sshs.mu.Lock()
	defer c.sshs.mu.Unlock()
	c.sshLoadLocked()
	var out []string
	for _, s := range c.sshs.items {
		if s.HostKey != "" && !s.NoChat {
			out = append(out, s.Name)
		}
	}
	return out
}

type sshView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Host        string    `json:"host"`
	Port        int       `json:"port"`
	User        string    `json:"user"`
	Auth        string    `json:"auth"`
	PublicKey   string    `json:"public_key,omitempty"`
	Trusted     bool      `json:"trusted"`
	Fingerprint string    `json:"fingerprint,omitempty"` // of the pinned key
	KeyType     string    `json:"key_type,omitempty"`
	Pending     string    `json:"pending,omitempty"` // fingerprint of the key waiting to be trusted
	PendingType string    `json:"pending_type,omitempty"`
	Chat        bool      `json:"chat"`
	Tested      time.Time `json:"tested,omitzero"`
	Error       string    `json:"error,omitempty"`
}

func sshFingerprint(line string) (string, string) {
	k, err := sshParseKeyLine(line)
	if err != nil {
		return "", ""
	}
	return ssh.FingerprintSHA256(k), k.Type()
}

func sshParseKeyLine(line string) (ssh.PublicKey, error) {
	if line == "" {
		return nil, errors.New("no key is saved for this server: remove it and add it again")
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	return k, err
}

func sshKeyLine(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func sshViewOf(s *SSHServer) sshView {
	v := sshView{ID: s.ID, Name: s.Name, Host: s.Host, Port: s.Port, User: s.User, Auth: s.Auth, PublicKey: s.PublicKey,
		Trusted: s.HostKey != "", Chat: !s.NoChat, Tested: s.Tested, Error: s.Error}
	v.Fingerprint, v.KeyType = sshFingerprint(s.HostKey)
	v.Pending, v.PendingType = sshFingerprint(s.Pending)
	return v
}

var (
	sshNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
	sshUserRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@+\\-]{0,127}$`) // also jo@example.local and EXAMPLE\jo, as accounts of a domain are written
	sshHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// sshCleanHost accepts a host name or an IP address (IPv6 with or without brackets), nothing else.
func sshCleanHost(h string) (string, error) {
	h = strings.TrimSpace(h)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.String(), nil
	}
	if !sshHostRe.MatchString(h) {
		return "", errors.New("the address must be a host name or an IP address, without a port or user")
	}
	return h, nil
}

func (s *SSHServer) addr() string  { return net.JoinHostPort(s.Host, strconv.Itoa(s.Port)) }
func (s *SSHServer) login() string { return s.User + "@" + s.Host }

// sshNewKey makes an ed25519 key pair: the private key as OpenSSH PEM and the authorized_keys line.
func sshNewKey(comment string) (string, string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	blk, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(blk)), sshKeyLine(sp) + " " + comment, nil
}

// ---- connecting ----

func (c *Controller) sshDialConn(ctx context.Context, addr string) (net.Conn, error) {
	if d := c.sshs.dial; d != nil {
		return d(ctx, addr)
	}
	// Local-only mode: the guard resolves the name itself and dials only addresses inside the network.
	return netguard.DialContext((&net.Dialer{Timeout: sshDialTimeout}).DialContext)(ctx, "tcp", addr)
}

// sshHostKeyAlgos are the host key algorithms that go with a pinned key, so the server offers that key and no other.
func sshHostKeyAlgos(k ssh.PublicKey) []string {
	if k.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{k.Type()}
}

var errSSHScanDone = errors.New("host key read")

// sshPlainHostKeyAlgos: plain host keys only, never host certificates. A certificate changes on every renewal and
// its fingerprint is not the one ssh-keygen prints for the server's key file, so it cannot be pinned.
var sshPlainHostKeyAlgos = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}

// sshScan connects just far enough to read the server's host key. No login is sent: the handshake is stopped
// at the host key, which comes before authentication. algos says which kinds of key to ask for.
func (c *Controller) sshScan(ctx context.Context, s *SSHServer, algos []string) (ssh.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, sshDialTimeout)
	defer cancel()
	conn, err := c.sshDialConn(ctx, s.addr())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(sshDialTimeout))
	var got ssh.PublicKey
	cfg := &ssh.ClientConfig{User: s.User, Timeout: sshDialTimeout, HostKeyAlgorithms: algos,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			got = key
			return errSSHScanDone
		}}
	_, _, _, err = ssh.NewClientConn(conn, s.addr(), cfg)
	if got != nil {
		return got, nil
	}
	if err == nil {
		err = errors.New("the server sent no host key")
	}
	return nil, err
}

// errSSHHostKey: the server showed a key other than the pinned one.
var errSSHHostKey = errors.New("the server's host key is not the one you trusted; nothing was sent to it. Check the server, then trust the new key under Settings → Connections → SSH servers")

// sshAnswerPassword answers a server that asks for the password as a question (keyboard-interactive): FreeBSD, and every
// server where PasswordAuthentication is off and PAM does the asking, take no password any other way. Only one hidden
// question gets the password, and only once: a second one is either the same question again (it was wrong) or something
// else, such as a one-time code, and then *asked says so. A password that the server already turned down the plain way
// (tried) is not sent again: a second failed sign-in each time would lock the account twice as fast.
func sshAnswerPassword(pw string, tried *bool, asked *error) ssh.KeyboardInteractiveChallenge {
	first := ""
	return func(_, _ string, questions []string, echos []bool) ([]string, error) {
		switch {
		case len(questions) == 0: // only a message
			return nil, nil
		case len(questions) == 1 && !echos[0] && first == "" && !sshAsksForCode(questions[0]):
			if *tried {
				*asked = errSSHPassword
				break
			}
			first = questions[0] + " "
			return []string{pw}, nil
		case len(questions) == 1 && first == questions[0]+" ":
			*asked = errSSHPassword
		default:
			*asked = errors.New("the server asks for more than a password, such as a one-time code, which Outpost cannot give: use a key for this server")
		}
		return nil, *asked
	}
}

// sshAsksForCode: a hidden question that wants a one-time code or a PIN, not the password. Password questions come in
// the server's language, so the codes are what is told apart. The name after "for" is an account or a server.
func sshAsksForCode(q string) bool {
	q, _, _ = strings.Cut(strings.ToLower(q), " for ")
	return sshCodeRe.MatchString(q)
}

var sshCodeRe = regexp.MustCompile(`code|token|verification|one[- ]time|\botp\b|\bpin\b`)

var errSSHPassword = errors.New("the server refused the password")

// sshConnect opens an authenticated connection to a server whose host key is trusted.
func (c *Controller) sshConnect(ctx context.Context, s *SSHServer) (*ssh.Client, error) {
	pinned, err := sshParseKeyLine(s.HostKey)
	if err != nil {
		return nil, errors.New("the server's host key has not been trusted yet (Settings → Connections → SSH servers)")
	}
	var auth []ssh.AuthMethod
	var asked error // why the server's questions could not be answered
	switch s.Auth {
	case sshAuthPassword:
		pw, err := c.decrypt(s.PasswordEnc)
		if err != nil || pw == "" {
			return nil, errors.New("no password is saved for this server")
		}
		tried := false
		auth = []ssh.AuthMethod{ssh.PasswordCallback(func() (string, error) { tried = true; return pw, nil }),
			ssh.KeyboardInteractive(sshAnswerPassword(pw, &tried, &asked))}
	default:
		pemText, err := c.decrypt(s.KeyEnc)
		if err != nil || pemText == "" {
			return nil, errors.New("the key for this server cannot be read; remove the server and add it again")
		}
		signer, err := ssh.ParsePrivateKey([]byte(pemText))
		if err != nil {
			return nil, errors.New("the key for this server cannot be read; remove the server and add it again")
		}
		auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	}
	mismatch := false
	cfg := &ssh.ClientConfig{User: s.User, Auth: auth, Timeout: sshDialTimeout,
		HostKeyAlgorithms: sshHostKeyAlgos(pinned),
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if key.Type() != pinned.Type() || !bytes.Equal(key.Marshal(), pinned.Marshal()) {
				mismatch = true
				return errSSHHostKey
			}
			return nil
		}}
	dctx, cancel := context.WithTimeout(ctx, sshDialTimeout)
	defer cancel()
	conn, err := c.sshDialConn(dctx, s.addr())
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(sshDialTimeout))
	cc, chans, reqs, err := ssh.NewClientConn(conn, s.addr(), cfg)
	if err != nil {
		conn.Close()
		if mismatch {
			return nil, errSSHHostKey
		}
		// A server that no longer offers the pinned key type fails in key exchange, before the callback runs.
		if strings.Contains(err.Error(), "no common algorithm for host key") {
			return nil, errSSHHostKey
		}
		if asked != nil {
			return nil, asked
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			if s.Auth == sshAuthPassword {
				return nil, errSSHPassword
			}
			return nil, fmt.Errorf("the server refused the key: add Outpost's public key for this server to ~/.ssh/authorized_keys of %s there", s.User)
		}
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(cc, chans, reqs), nil
}

// capWriter keeps the first max bytes and counts the rest.
type capWriter struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	max  int
	lost int
	more chan struct{} // if set (with room for one), told that something was written
}

func (w *capWriter) Write(p []byte) (int, error) {
	select {
	case w.more <- struct{}{}:
	default:
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
		w.lost += len(p) - min(room, len(p))
	} else {
		w.lost += len(p)
	}
	return len(p), nil
}

func (w *capWriter) cut() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lost > 0
}

func (w *capWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.ToValidUTF8(w.buf.String(), "�")
}

type sshResult struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  int    `json:"exit_code"` // -1: the command ended without one (killed by a signal, or the connection dropped)
	Truncated bool   `json:"truncated,omitempty"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	// Background: the command ended, but its output was still held open, so something it started runs on. What that
	// prints later is in nobody's hands.
	Background bool `json:"background,omitempty"`
}

// sshCheckCommand: one command, short enough to read in full on a card, with nothing in it that could hide part of
// it from the person who approves it.
func sshCheckCommand(cmd string) error {
	if strings.TrimSpace(cmd) == "" {
		return errors.New("give a command to run")
	}
	if len([]rune(cmd)) > sshMaxCommand {
		return fmt.Errorf("the command is longer than %d characters; put long scripts in a file on the server and run that", sshMaxCommand)
	}
	if strings.Count(cmd, "\n") >= sshMaxLines {
		return fmt.Errorf("the command has more than %d lines; put long scripts in a file on the server and run that", sshMaxLines)
	}
	for _, r := range cmd {
		switch {
		case r == '\n' || r == '\t':
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == ' ', r == ' ':
			return errors.New("the command contains control or invisible characters")
		}
	}
	return nil
}

func sshClampTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return sshDefaultTimeout
	}
	return min(d, sshMaxTimeout)
}

// errSSHStopped: the command had started when the request that asked for it ended (the chat was stopped, the
// caller went away), and it was killed.
var errSSHStopped = errors.New("the command was started, then stopped because the request ended before it finished")

// sshRanOutcome is the audit outcome of a command that ran.
func sshRanOutcome(res *sshResult) string {
	s := fmt.Sprintf("exit %d", res.ExitCode)
	if res.Background {
		s += ", something it started runs on"
	}
	return s
}

// sshFailOutcome is the audit outcome of a run that returned an error.
func sshFailOutcome(err error) string {
	if errors.Is(err, errSSHStopped) {
		return "started, then stopped: the request ended"
	}
	return "not run: " + clipText(err.Error(), 80)
}

// After a command has ended, its last output may still be on its way, or a program it left running may hold the output
// open for days. Nothing tells the two apart, so what comes is read until it has been quiet for sshDrainQuiet, and for
// sshDrainMax at most. A command that leaves nothing behind closes its output and waits for neither.
var sshDrainQuiet, sshDrainMax = 2 * time.Second, 10 * time.Second // variables for the tests

// sshProc is one command started on a server. ssh.Session is not used because its Wait returns only when all output is
// closed, which a program left in the background puts off, and it does not pass on the exit code before that.
type sshProc struct {
	ch     ssh.Channel
	ended  chan struct{} // closed when the server said how the command ended; code is set then
	code   int           // the exit code, -1 when a signal ended it
	closed chan struct{} // closed when the channel is closed and everything that came was read
}

func sshStart(client *ssh.Client, command string, stdout, stderr io.Writer) (*sshProc, error) {
	ch, reqs, err := client.OpenChannel("session", nil)
	if err != nil {
		return nil, err
	}
	p := &sshProc{ch: ch, ended: make(chan struct{}), closed: make(chan struct{})}
	var reading sync.WaitGroup
	reading.Add(3)
	go func() {
		defer reading.Done()
		said := false
		end := func(code int) {
			if !said {
				said, p.code = true, code
				close(p.ended)
			}
		}
		for req := range reqs {
			switch {
			case req.Type == "exit-status" && len(req.Payload) >= 4:
				end(int(binary.BigEndian.Uint32(req.Payload)))
			case req.Type == "exit-signal":
				end(-1)
			}
			if req.WantReply {
				_ = req.Reply(false, nil) // keepalives; OpenSSH answers the same
			}
		}
	}()
	go func() { defer reading.Done(); _, _ = io.Copy(stdout, ch) }()
	go func() { defer reading.Done(); _, _ = io.Copy(stderr, ch.Stderr()) }()
	go func() { reading.Wait(); close(p.closed) }()
	ok, err := ch.SendRequest("exec", true, ssh.Marshal(struct{ Command string }{command}))
	if err == nil && !ok {
		err = errors.New("the server refused to run the command")
	}
	if err != nil {
		ch.Close()
		return nil, err
	}
	_ = ch.CloseWrite() // no keyboard input
	return p, nil
}

// kill asks the server to end the command.
func (p *sshProc) kill() {
	_, _ = p.ch.SendRequest("signal", false, ssh.Marshal(struct{ Signal string }{string(ssh.SIGKILL)}))
}

// drain reads what still comes after the command ended. It reports whether the output was still open at the end.
func (p *sshProc) drain(ctx context.Context, more <-chan struct{}) bool {
	quiet, most := time.NewTimer(sshDrainQuiet), time.NewTimer(sshDrainMax)
	defer quiet.Stop()
	defer most.Stop()
	for {
		select {
		case <-p.closed:
			return false
		case <-more:
			quiet.Reset(sshDrainQuiet)
			continue
		case <-quiet.C:
		case <-most.C:
		case <-ctx.Done(): // nobody waits any more: only what has arrived already is read
			select {
			case <-p.closed:
			case <-time.After(200 * time.Millisecond):
			}
		}
		select {
		case <-p.closed: // at the same moment
			return false
		default:
			return true
		}
	}
}

// sshRun runs one command on a server and waits for it. An error means it could not be run at all (or, for
// errSSHStopped, not to its end); a command that ran and failed is a result with its exit code.
func (c *Controller) sshRun(ctx context.Context, s *SSHServer, command string, timeout time.Duration) (*sshResult, error) {
	if err := sshCheckCommand(command); err != nil {
		return nil, err
	}
	timeout = sshClampTimeout(timeout)
	c.sshs.mu.Lock()
	if c.sshs.sem == nil {
		c.sshs.sem = make(chan struct{}, sshMaxParallel)
	}
	sem := c.sshs.sem
	c.sshs.mu.Unlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	client, err := c.sshConnect(ctx, s)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	// The time limit covers everything after sign-in: opening the session and starting the command too, so a
	// server that stops answering cannot hold this call (and its slot) for ever. Closing the connection is what
	// unblocks every step.
	more := make(chan struct{}, 1)
	stdout, stderr := &capWriter{max: sshMaxOutput, more: more}, &capWriter{max: sshMaxOutput, more: more}
	result := func(res sshResult) *sshResult {
		res.Stdout, res.Stderr, res.Truncated = stdout.String(), stderr.String(), stdout.cut() || stderr.cut()
		return &res
	}
	limit, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type start struct {
		p   *sshProc
		err error
	}
	starting := make(chan start, 1)
	go func() {
		p, err := sshStart(client, command, stdout, stderr)
		starting <- start{p, err}
	}()
	var p *sshProc
	select {
	case st := <-starting:
		if st.err != nil {
			return nil, st.err
		}
		p = st.p
	case <-limit.Done():
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return result(sshResult{ExitCode: -1, TimedOut: true}), nil
	}
	select {
	case <-p.ended:
	case <-p.closed:
	case <-limit.Done():
	}
	select {
	case <-p.ended: // also when the time limit or the end of the request came at the same moment: it did finish
		background := p.drain(ctx, more)
		return result(sshResult{ExitCode: p.code, Background: background}), nil
	default:
	}
	select {
	case <-p.closed: // the connection dropped or the server sent no exit status
		res := result(sshResult{ExitCode: -1})
		if res.Stderr == "" {
			res.Stderr = (&ssh.ExitMissingError{}).Error()
		}
		return res, nil
	default:
	}
	// Without a terminal, closing the connection does not always stop the program, so ask the server to kill it
	// first, but never wait on a server that has stopped listening.
	asked := make(chan struct{})
	go func() { p.kill(); close(asked) }()
	select {
	case <-asked:
	case <-time.After(2 * time.Second):
	}
	client.Close()
	if ctx.Err() != nil {
		return nil, errSSHStopped // it ran for a while: nobody may say (or log) that it did not run
	}
	return result(sshResult{ExitCode: -1, TimedOut: true}), nil
}

// sshAuditText is the audit line of one run. The log cuts long details, so the line carries the length and a
// fingerprint of the whole command before the command itself: a long command cannot hide its end from the log.
func sshAuditText(server, outcome, command string) string {
	h := sha256.Sum256([]byte(command))
	return fmt.Sprintf("%s (%s; %d chars, sha256 %s): %s", server, outcome, len([]rune(command)), hex.EncodeToString(h[:8]), command)
}

// authAdminToken is for the two routes `outpost ssh` calls: an admin's session, or an admin's Full access API
// token (the same rule as running a command on a node). Everything that changes a server stays session-only.
func (c *Controller) authAdminToken(h http.HandlerFunc) http.HandlerFunc {
	return c.authCheck(h, true, true)
}

// ---- routes (admins only: none of these is in the user route table, so scopeGate refuses everyone else too) ----

func (c *Controller) sshRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ssh-servers", c.authAdminToken(c.handleListSSH))
	mux.HandleFunc("POST /api/ssh-servers", c.authAdmin(c.handleAddSSH))
	mux.HandleFunc("POST /api/ssh-servers/{id}", c.authAdmin(c.handleEditSSH))
	mux.HandleFunc("POST /api/ssh-servers/{id}/scan", c.authAdmin(c.handleScanSSH))
	mux.HandleFunc("POST /api/ssh-servers/{id}/trust", c.authAdmin(c.handleTrustSSH))
	mux.HandleFunc("POST /api/ssh-servers/{id}/test", c.authAdmin(c.handleTestSSH))
	mux.HandleFunc("POST /api/ssh-servers/{id}/run", c.authAdminToken(c.handleRunSSH))
	mux.HandleFunc("DELETE /api/ssh-servers/{id}", c.authAdmin(c.handleDeleteSSH))
}

func (c *Controller) handleListSSH(w http.ResponseWriter, r *http.Request) {
	c.sshs.mu.Lock()
	c.sshLoadLocked()
	out := make([]sshView, 0, len(c.sshs.items))
	for _, s := range c.sshs.items {
		out = append(out, sshViewOf(s))
	}
	c.sshs.mu.Unlock()
	writeJSON(w, 200, out)
}

func (c *Controller) handleAddSSH(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Host     string `json:"host"`
		Port     int    `json:"port"`
		User     string `json:"user"`
		Auth     string `json:"auth"`
		Password string `json:"password"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	bad := func(msg string) { writeJSON(w, 400, map[string]string{"error": msg}) }
	s := &SSHServer{ID: newID("ssh"), Name: strings.ToLower(strings.TrimSpace(req.Name)), User: strings.TrimSpace(req.User), Port: req.Port, Auth: req.Auth}
	if !sshNameRe.MatchString(s.Name) {
		bad("the name must be one word of letters, digits, dots and dashes, such as web01")
		return
	}
	host, err := sshCleanHost(req.Host)
	if err != nil {
		bad(err.Error())
		return
	}
	s.Host = host
	if !sshUserRe.MatchString(s.User) {
		bad("give the user to sign in as, such as admin")
		return
	}
	if s.Port == 0 {
		s.Port = 22
	}
	if s.Port < 1 || s.Port > 65535 {
		bad("the port must be between 1 and 65535")
		return
	}
	switch s.Auth {
	case sshAuthPassword:
		if req.Password == "" || len(req.Password) > 1024 {
			bad("give the password")
			return
		}
		if s.PasswordEnc, err = c.encrypt(req.Password); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	case sshAuthKey, "":
		s.Auth = sshAuthKey
		priv, pub, err := sshNewKey("outpost-" + s.Name)
		if err == nil {
			s.KeyEnc, err = c.encrypt(priv)
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		s.PublicKey = pub
	default:
		bad("sign in with a key or a password")
		return
	}
	c.sshs.mu.Lock()
	c.sshLoadLocked()
	msg := ""
	if len(c.sshs.items) >= maxSSHServers {
		msg = fmt.Sprintf("at most %d servers", maxSSHServers)
	}
	for _, o := range c.sshs.items {
		if o.Name == s.Name {
			msg = "there is already a server with that name"
		}
	}
	if msg == "" {
		c.sshs.items = append(c.sshs.items, s)
		err = c.sshSaveLocked()
	}
	c.sshs.mu.Unlock()
	if msg != "" {
		bad(msg)
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.audit(r, "ssh.add", s.Name+" "+s.login())
	c.sshScanInto(context.WithoutCancel(r.Context()), s.ID) // read the host key for the admin to compare; it is not trusted yet
	c.writeSSH(w, s.ID)
}

// writeSSH answers with a server as it is now; it may have been removed while its key was read.
func (c *Controller) writeSSH(w http.ResponseWriter, id string) {
	s := c.sshByID(id)
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("server")})
		return
	}
	writeJSON(w, 200, sshViewOf(s))
}

// sshScanInto reads the server's host key and records it as waiting to be trusted (or the error). ctx must not end with the
// page that asked: what came of that would be saved as the server's error. Each step has its own time limit.
func (c *Controller) sshScanInto(ctx context.Context, id string) {
	s := c.sshByID(id)
	if s == nil {
		return
	}
	// A server may hold several host keys. Ask for the pinned kind first, so a server that only gained another
	// kind of key is not reported as changed; if it no longer shows the pinned key, read whatever it shows now.
	var key ssh.PublicKey
	var err error
	if pinned, perr := sshParseKeyLine(s.HostKey); perr == nil {
		if k, e := c.sshScan(ctx, s, sshHostKeyAlgos(pinned)); e == nil && sshKeyLine(k) == s.HostKey {
			key = k
		}
	}
	if key == nil {
		key, err = c.sshScan(ctx, s, sshPlainHostKeyAlgos)
	}
	_, _ = c.sshUpdate(id, func(x *SSHServer) {
		if err != nil {
			x.Error = "could not read the host key: " + explainErr(err)
			return
		}
		x.Error = ""
		if line := sshKeyLine(key); line == x.HostKey {
			x.Pending = ""
		} else {
			x.Pending = line
		}
	})
}

func (c *Controller) handleEditSSH(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Chat     *bool   `json:"chat"`
		Password *string `json:"password"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	enc := ""
	if req.Password != nil {
		if *req.Password == "" || len(*req.Password) > 1024 {
			writeJSON(w, 400, map[string]string{"error": "give the password"})
			return
		}
		var err error
		if enc, err = c.encrypt(*req.Password); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	wrongAuth := false
	s, err := c.sshUpdate(r.PathValue("id"), func(x *SSHServer) {
		if enc != "" && x.Auth != sshAuthPassword {
			wrongAuth = true
			return
		}
		if req.Chat != nil {
			x.NoChat = !*req.Chat
		}
		if enc != "" {
			x.PasswordEnc, x.Tested, x.Error = enc, time.Time{}, "" // what a test said was about the old one
		}
	})
	switch {
	case s == nil:
		writeJSON(w, 404, map[string]string{"error": gone("server")})
	case wrongAuth:
		writeJSON(w, 400, map[string]string{"error": "this server signs in with a key"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": err.Error()})
	default:
		c.audit(r, "ssh.edit", s.Name)
		writeJSON(w, 200, sshViewOf(s))
	}
}

func (c *Controller) handleScanSSH(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if c.sshByID(id) == nil {
		writeJSON(w, 404, map[string]string{"error": gone("server")})
		return
	}
	c.sshScanInto(context.WithoutCancel(r.Context()), id)
	c.writeSSH(w, id)
}

// handleTrustSSH pins the key that is waiting, but only if it is the one whose fingerprint the admin was shown.
func (c *Controller) handleTrustSSH(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	ok := false
	s, err := c.sshUpdate(r.PathValue("id"), func(x *SSHServer) {
		if fp, _ := sshFingerprint(x.Pending); fp != "" && fp == req.Fingerprint {
			x.HostKey, x.Pending, x.Error, ok = x.Pending, "", "", true
		}
	})
	switch {
	case s == nil:
		writeJSON(w, 404, map[string]string{"error": gone("server")})
	case !ok:
		writeJSON(w, 409, map[string]string{"error": "the server's key changed since it was shown; check it again"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": err.Error()})
	default:
		c.audit(r, "ssh.trust", s.Name+" "+req.Fingerprint)
		writeJSON(w, 200, sshViewOf(s))
	}
}

// handleTestSSH signs in and out again, to check the key or password works.
func (c *Controller) handleTestSSH(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s := c.sshByID(id)
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("server")})
		return
	}
	client, err := c.sshConnect(context.WithoutCancel(r.Context()), s) // as in sshScanInto
	if err == nil {
		client.Close()
	}
	s, _ = c.sshUpdate(id, func(x *SSHServer) {
		x.Tested, x.Error = time.Now(), ""
		if err != nil {
			x.Error = explainErr(err)
		}
	})
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("server")})
		return
	}
	writeJSON(w, 200, sshViewOf(s))
}

// handleRunSSH POST /api/ssh-servers/{id}/run {command, timeout_s}: what `outpost ssh` calls. The id may be the name.
func (c *Controller) handleRunSSH(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command  string `json:"command"`
		TimeoutS int    `json:"timeout_s"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	s := c.sshByName(r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("server")})
		return
	}
	res, err := c.sshRun(r.Context(), s, req.Command, time.Duration(req.TimeoutS)*time.Second)
	if err != nil {
		c.audit(r, "ssh.run", sshAuditText(s.Name, sshFailOutcome(err), req.Command))
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	c.audit(r, "ssh.run", sshAuditText(s.Name, sshRanOutcome(res), req.Command))
	writeJSON(w, 200, res)
}

func (c *Controller) handleDeleteSSH(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.sshs.mu.Lock()
	c.sshLoadLocked()
	name := ""
	var err error
	for i, s := range c.sshs.items {
		if s.ID == id {
			name = s.Name
			c.sshs.items = append(c.sshs.items[:i], c.sshs.items[i+1:]...) // its key and password go with it
			err = c.sshSaveLocked()
			break
		}
	}
	c.sshs.mu.Unlock()
	switch {
	case name == "":
		writeJSON(w, 404, map[string]string{"error": gone("server")})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": err.Error()})
	default:
		c.audit(r, "ssh.delete", name)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
