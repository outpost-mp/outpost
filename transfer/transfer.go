// Package transfer moves large files between Outpost machines in hash-checked
// chunks. A Server hands out files to holders of a granted token over TLS with
// its own self-signed certificate; Fetch downloads one file from several
// peers at once, pins every peer's certificate fingerprint, resumes after a
// dropped connection, and only publishes the file if the whole-file SHA-256
// matches the hash the caller got from a trusted place (the controller).
// It depends on nothing but the standard library.
package transfer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/store"
)

const (
	// ChunkSize is the unit of work split across peers and retried on failure.
	ChunkSize = 64 << 20
	// DefaultPort is the port peers serve on.
	DefaultPort = 8444
)

// ErrHashMismatch is returned when the finished file does not match the
// expected SHA-256. The partial file is deleted.
var ErrHashMismatch = errors.New("transfer: file does not match the expected SHA-256")

// ---------- certificates ----------

// Fingerprint is the lowercase hex SHA-256 of a DER certificate.
func Fingerprint(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

// ClockFloor is a date before which no Outpost that has this line can run: an earlier clock is certainly wrong.
var ClockFloor = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// CertDates is how long a certificate made now is good for: ten years, counted so that it is also good when the clock
// turns out to have been wrong (a machine without a battery clock starts in 1970 or 2020).
func CertDates(now time.Time) (from, to time.Time) {
	from, to = now.Add(-time.Hour), now
	if to.Before(ClockFloor) {
		to = ClockFloor
	}
	if from.After(ClockFloor) {
		from = ClockFloor
	}
	return from, to.AddDate(10, 0, 0)
}

// LoadOrCreateCert keeps a self-signed certificate in dir (peer.crt, peer.key)
// and returns it with its fingerprint.
func LoadOrCreateCert(dir, name string) (tls.Certificate, string, error) {
	crt, key := filepath.Join(dir, "peer.crt"), filepath.Join(dir, "peer.key")
	if c, err := tls.LoadX509KeyPair(crt, key); err == nil {
		return c, Fingerprint(c.Certificate[0]), nil
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	from, to := CertDates(time.Now())
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "Outpost peer " + name},
		NotBefore:    from,
		NotAfter:     to,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	kb, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	c, err := tls.LoadX509KeyPair(crt, key)
	return c, Fingerprint(der), err
}

// PinTLS trusts exactly the certificate with this fingerprint.
func PinTLS(fp string) *tls.Config {
	want := strings.ToLower(fp)
	return &tls.Config{
		InsecureSkipVerify: true, // replaced by the pin check
		MinVersion:         tls.VersionTLS12,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || Fingerprint(raw[0]) != want {
				return refusal{errors.New("peer certificate does not match the pinned fingerprint")}
			}
			return nil
		},
	}
}

// ---------- server ----------

// Resolver maps a file ID to a local path. ok=false means "not served".
type Resolver func(id string) (path string, ok bool)

// Server serves files to clients that present a granted token.
type Server struct {
	Resolve Resolver
	Cert    tls.Certificate
	Chunk   int64 // chunk size for the hash list; 0 = ChunkSize

	// Stream, when set, takes over a connection that presented a granted stream token
	// (see stream.go). It owns the connection and must close it.
	Stream func(net.Conn)

	mu        sync.Mutex
	tokens    map[string]time.Time
	streamTok map[string]time.Time
	hashes    map[string]*hashList
}

type hashList struct {
	size  int64
	mtime time.Time
	hs    []string
}

// ChunkList is the response of GET /v1/chunks/<id>.
type ChunkList struct {
	Size   int64    `json:"size"`
	Chunk  int64    `json:"chunk"`
	Hashes []string `json:"hashes"`
}

// Grant lets the holder of token download until ttl passes. ttl <= 0 revokes it.
func (s *Server) Grant(token string, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		s.tokens = map[string]time.Time{}
	}
	if ttl <= 0 {
		delete(s.tokens, token)
		return
	}
	s.tokens[token] = time.Now().Add(ttl)
	for t, exp := range s.tokens { // drop expired grants
		if time.Now().After(exp) {
			delete(s.tokens, t)
		}
	}
}

func (s *Server) authorized(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || got == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	okAny := false
	for t, exp := range s.tokens { // compare all, so timing does not reveal a prefix
		if subtle.ConstantTimeCompare([]byte(t), []byte(got)) == 1 && time.Now().Before(exp) {
			okAny = true
		}
	}
	return okAny
}

// Handler returns the HTTP handler: /v1/file/<id> (Range supported) and /v1/chunks/<id>.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/file/{id...}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.lookup(w, r)
		if !ok {
			return
		}
		f, err := os.Open(p)
		if err != nil {
			http.Error(w, "unavailable", http.StatusNotFound)
			return
		}
		defer f.Close()
		st, _ := f.Stat()
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", st.ModTime(), f)
	})
	mux.HandleFunc("GET /v1/speed", s.speedHandler)
	mux.HandleFunc("GET /v1/chunks/{id...}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.lookup(w, r)
		if !ok {
			return
		}
		cl, err := s.chunkList(r.PathValue("id"), p)
		if err != nil {
			http.Error(w, "unavailable", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cl)
	})
	return mux
}

func (s *Server) lookup(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return "", false
	}
	p, ok := s.Resolve(r.PathValue("id"))
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return "", false
	}
	return p, true
}

// Forget drops what is kept of these files (chunkList). Call it when they are no longer served: after Resolve stopped
// finding them, or a list that is being worked out just then would stay.
func (s *Server) Forget(paths ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range paths {
		delete(s.hashes, p)
	}
}

// Known is how many files the server keeps the chunk hashes of.
func (s *Server) Known() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.hashes)
}

// chunkList hashes the chunks of the file that id stands for once and caches the result until it changes or is no
// longer served.
func (s *Server) chunkList(id, path string) (*ChunkList, error) {
	st, err := os.Stat(path)
	if err != nil {
		s.Forget(path)
		return nil, err
	}
	chunk := s.Chunk
	if chunk <= 0 {
		chunk = ChunkSize
	}
	s.mu.Lock()
	if s.hashes == nil {
		s.hashes = map[string]*hashList{}
	}
	if h := s.hashes[path]; h != nil && h.size == st.Size() && h.mtime.Equal(st.ModTime()) {
		s.mu.Unlock()
		return &ChunkList{Size: h.size, Chunk: chunk, Hashes: h.hs}, nil
	}
	s.mu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var hs []string
	for off := int64(0); off < st.Size(); off += chunk {
		h := sha256.New()
		if _, err := io.CopyN(h, f, min(chunk, st.Size()-off)); err != nil {
			return nil, err
		}
		hs = append(hs, hex.EncodeToString(h.Sum(nil)))
	}
	s.mu.Lock()
	s.hashes[path] = &hashList{size: st.Size(), mtime: st.ModTime(), hs: hs}
	s.mu.Unlock()
	if _, ok := s.Resolve(id); !ok { // taken back while this ran, and Forget may have passed
		s.Forget(path)
	}
	return &ChunkList{Size: st.Size(), Chunk: chunk, Hashes: hs}, nil
}

// ---------- client ----------

// Peer is one machine to fetch from.
type Peer struct {
	Name        string `json:"name"`
	Addr        string `json:"addr"` // host:port
	Fingerprint string `json:"fingerprint"`
}

// Request describes one file to fetch.
type Request struct {
	ID       string // file ID on the peers
	Dest     string // final path; Dest+".part" and Dest+".part.done" hold progress
	Size     int64
	SHA256   string // expected whole-file hash (required)
	Peers    []Peer
	Token    string
	Chunk    int64            // 0 = ChunkSize; must match the peers' chunk list to be used
	Progress func(done int64) // called after each finished chunk
	Room     func() error     // when set, asked before each write (by one writer at a time); an error ends the copy
}

// Result lists peers that served data failing its chunk hash or the final hash.
type Result struct {
	Bad []string
}

type fetchState struct {
	req    Request
	chunk  int64
	n      int
	hashes []string // chunk hashes from a peer (untrusted; the final hash is the authority)
	listBy string   // the peer that sent hashes

	mu       sync.Mutex
	pending  []int
	inflight int // chunks a worker is fetching right now
	attempts map[int]int
	partial  map[int]*partChunk // what a cut connection left of a chunk
	left     map[string]bool    // peers whose worker has ended: others may take the chunks they began
	done     map[int]bool
	doneSize int64
	pmu      sync.Mutex // serialises Progress calls so they never go backwards
	reported int64
	by       map[int]string // chunk -> peer that served it
	bad      map[string]bool
	suspect  map[string]bool // sent a chunk that does not match another peer's hash list: bad only if that list proves right
	f        *os.File
	log      *os.File
	roomMu   sync.Mutex // one question to req.Room at a time
}

// noRedirect keeps a request at the peer it was sent to: the answer that points elsewhere is the answer.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Fetch downloads req.ID from the peers into req.Dest.
func Fetch(ctx context.Context, req Request) (Result, error) {
	if req.SHA256 == "" || req.Size <= 0 || len(req.Peers) == 0 {
		return Result{}, errors.New("transfer: need a SHA-256, a size and at least one peer")
	}
	st := &fetchState{req: req, chunk: req.Chunk, attempts: map[int]int{}, done: map[int]bool{}, by: map[int]string{}, left: map[string]bool{}, bad: map[string]bool{}, suspect: map[string]bool{}}
	if st.chunk <= 0 {
		st.chunk = ChunkSize
	}
	st.n = int((req.Size + st.chunk - 1) / st.chunk)
	part := req.Dest + ".part"
	if err := os.MkdirAll(filepath.Dir(req.Dest), 0o755); err != nil {
		return Result{}, err
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return Result{}, err
	}
	defer f.Close()
	st.f = f
	here, err := f.Stat()
	if err != nil {
		return Result{}, err
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	fresh := !st.loadDone(part+".done", here.Size())
	if fresh {
		flags |= os.O_TRUNC
	}
	lg, err := os.OpenFile(part+".done", flags, 0o644)
	if err != nil {
		return Result{}, err
	}
	defer lg.Close()
	if fresh { // written before the file gets its full size: after that, a chunk that is not there cannot be told from one that is
		if _, err := fmt.Fprintln(lg, st.doneHead()); err != nil {
			return Result{}, err
		}
		for i := range st.done {
			if _, err := fmt.Fprintln(lg, i); err != nil {
				return Result{}, err
			}
		}
	}
	if err := f.Truncate(req.Size); err != nil {
		return Result{}, err
	}
	st.log = lg
	for i := 0; i < st.n; i++ {
		if st.done[i] {
			st.doneSize += min(st.chunk, req.Size-int64(i)*st.chunk)
		} else {
			st.pending = append(st.pending, i)
		}
	}
	resumed := len(st.done) > 0
	clients := make([]*http.Client, len(req.Peers))
	for i, p := range req.Peers {
		clients[i] = &http.Client{Transport: &http.Transport{TLSClientConfig: PinTLS(p.Fingerprint), DisableKeepAlives: false}, CheckRedirect: noRedirect}
		defer clients[i].CloseIdleConnections() // else the last connections of every copy stay open on both nodes for good
	}
	st.hashes = st.chunkHashes(ctx, clients)

	if len(st.pending) > 0 {
		if err := st.run(ctx, clients); err != nil {
			return st.result(), err
		}
	}
	// whole-file check against the trusted hash
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return st.result(), err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return st.result(), err
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), req.SHA256) {
		f.Close()
		lg.Close()
		os.Remove(part)
		os.Remove(part + ".done")
		st.mu.Lock()
		switch {
		case resumed: // the bad bytes may be from before, or lost in a power cut: the next try starts afresh and can tell
		case st.hashes != nil:
			st.bad[st.listBy] = true // every chunk matched the list, so the list is what is wrong
		default:
			for _, p := range st.by { // we cannot tell who sent the bad bytes
				st.bad[p] = true
			}
		}
		st.mu.Unlock()
		return st.result(), ErrHashMismatch
	}
	st.mu.Lock()
	for p := range st.suspect { // the whole file is right, so the hash list was too
		st.bad[p] = true
	}
	st.mu.Unlock()
	f.Close()
	lg.Close()
	if err := store.RenameSynced(part, req.Dest); err != nil {
		return st.result(), err
	}
	os.Remove(part + ".done")
	return st.result(), nil
}

func (s *fetchState) result() Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	var r Result
	for p := range s.bad {
		r.Bad = append(r.Bad, p)
	}
	return r
}

// doneHead is the first line of the list of finished chunks: the file and chunk size they belong to.
func (s *fetchState) doneHead() string {
	return "sha256:" + strings.ToLower(s.req.SHA256) + ":" + strconv.FormatInt(s.chunk, 10)
}

// loadDone reads the list of finished chunks into s.done. It is false when the list has to be written anew: there is
// none for this very file (a list left by an older file of the same name would pass off its chunks as this one's; lists
// from before 2026-12-24 do not say), or it names chunks that a file of size bytes does not hold, because something else
// cut the file since. Those are fetched again.
func (s *fetchState) loadDone(path string, size int64) bool {
	head, listed, ok := readDone(path)
	if !ok || head != "" && head != s.doneHead() {
		return false
	}
	whole := true
	for _, i := range listed {
		if i >= s.n {
			continue
		}
		if min(int64(i+1)*s.chunk, s.req.Size) > size {
			whole = false
			continue
		}
		s.done[i] = true
	}
	return whole
}

// readDone reads a list of finished chunks: its first line ("" in a list from before 2026-12-24) and their numbers.
func readDone(path string) (head string, chunks []int, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", nil, false
	}
	lines := strings.Fields(string(b))
	if len(lines) == 0 {
		return "", nil, false
	}
	if strings.HasPrefix(lines[0], "sha256:") {
		head = lines[0]
	}
	for _, ln := range lines {
		if i, err := strconv.Atoi(ln); err == nil && i >= 0 {
			chunks = append(chunks, i)
		}
	}
	return head, chunks, true
}

// PartDone says how much of an unfinished file has arrived when its list of finished chunks (part+".done") lies beside
// it: done bytes in all, of which the first lead without a gap. Such a file has its full size from the start and holes
// where chunks are missing, so its size says nothing. ok is false without a list: then the file has no holes.
func PartDone(part string) (done, lead int64, ok bool) {
	return partDone(part, "")
}

// partDone is PartDone; with a SHA-256, a list that belongs to another file counts as empty.
func partDone(part, sha string) (done, lead int64, ok bool) {
	head, chunks, ok := readDone(part + ".done")
	if !ok {
		_, err := os.Stat(part + ".done")
		return 0, 0, err == nil // an empty list: nothing is known to have arrived
	}
	st, err := os.Stat(part)
	if err != nil {
		return 0, 0, true
	}
	chunk := int64(ChunkSize)
	if f := strings.Split(head, ":"); len(f) == 3 {
		if sha != "" && !strings.EqualFold(f[1], sha) {
			return 0, 0, true
		}
		if c, err := strconv.ParseInt(f[2], 10, 64); err == nil && c > 0 {
			chunk = c
		}
	}
	have := map[int]bool{}
	for _, i := range chunks {
		if off := int64(i) * chunk; !have[i] && off/chunk == int64(i) && off < st.Size() {
			have[i] = true
			done += min(chunk, st.Size()-off)
		}
	}
	for i := 0; have[i]; i++ {
		lead = min(int64(i+1)*chunk, st.Size())
	}
	return done, lead, true
}

// SettlePart makes the unfinished file of a stopped Fetch one that an ordinary download can go on with: it is cut to
// the chunks that arrived without a gap, and its list is removed. sha is the SHA-256 the file is to have ("" when not
// known). Without a list it does nothing. When it is stopped halfway, both files still say the truth to Fetch and to
// SettlePart: the list only counts as far as the file goes.
func SettlePart(part, sha string) error {
	_, lead, ok := partDone(part, sha)
	if !ok {
		return nil
	}
	if err := os.Truncate(part, lead); err != nil && !errors.Is(err, os.ErrNotExist) {
		if err := os.Remove(part); err != nil {
			return err
		}
	}
	return os.Remove(part + ".done")
}

func (s *fetchState) newReq(ctx context.Context, p Peer, path string) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, "GET", "https://"+p.Addr+(&url.URL{Path: path}).EscapedPath(), nil) // a file's name may hold #, ? or %
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+s.req.Token)
	return r, nil
}

// chunkHashes asks the peers in turn for the chunk hash list; nil if none answers.
func (s *fetchState) chunkHashes(ctx context.Context, clients []*http.Client) []string {
	for i, p := range s.req.Peers {
		r, err := s.newReq(ctx, p, "/v1/chunks/"+s.req.ID)
		if err != nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Minute) // peers hash the file on first request
		resp, err := clients[i].Do(r.WithContext(cctx))
		if err != nil {
			cancel()
			continue
		}
		var cl ChunkList
		err = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&cl)
		resp.Body.Close()
		cancel()
		if resp.StatusCode == 200 && err == nil && cl.Size == s.req.Size && cl.Chunk == s.chunk && len(cl.Hashes) == s.n {
			s.listBy = p.Name
			return cl.Hashes
		}
	}
	return nil
}

// next hands out a pending chunk: first one that this peer began, then one
// that is free. A chunk that another peer began is left to that peer for a few
// tries, and for twice as many after each change of hands: two peers on links
// that are often cut would otherwise start each other's chunks over again
// without an end, while a peer that hardly moves must not hold the copy up.
// With nothing to hand out it reports wait while another worker still has a
// chunk in flight or to go on with, because that chunk may fail and come back:
// a worker that left at that point could leave it unfetched.
func (s *fetchState) next(peer string) (i int, ok, wait bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := -1
	for k, c := range s.pending {
		p := s.partial[c]
		if p != nil && p.n > 0 && p.peer == peer {
			at = k
			break
		}
		if at < 0 && (p == nil || p.n == 0 || s.left[p.peer] || p.tries >= triesHeld<<min(p.hands, 20)) {
			at = k
		}
	}
	if at < 0 {
		return 0, false, s.inflight > 0 || len(s.pending) > 0
	}
	i = s.pending[at]
	s.pending = append(s.pending[:at], s.pending[at+1:]...)
	s.inflight++
	return i, true, false
}

// finished ends a chunk handed out by next; failed puts it back in the queue.
func (s *fetchState) finished(i int, failed bool) {
	s.mu.Lock()
	if failed {
		s.pending = append(s.pending, i)
	}
	s.inflight--
	s.mu.Unlock()
}

// run starts one worker per peer and waits until every chunk is done.
func (s *fetchState) run(ctx context.Context, clients []*http.Client) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	fail := func(e error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
		cancel()
	}
	alive := len(s.req.Peers)
	var aliveMu sync.Mutex
	for pi := range s.req.Peers {
		wg.Add(1)
		go func(pi int) {
			defer wg.Done()
			p := s.req.Peers[pi]
			strikes, since := 0, time.Now() // failures in a row, and when data last arrived
			refused := false                // the last failure was an answer, not silence
			// The last peer left is asked for giveUpAfter: a cut in the network ends, and there is nobody else.
			more := func() bool {
				if strikes < 3 {
					return true
				}
				aliveMu.Lock()
				defer aliveMu.Unlock()
				return !refused && alive == 1 && time.Since(since) < giveUpAfter
			}
			for ctx.Err() == nil && more() {
				i, ok, wait := s.next(p.Name)
				if wait {
					select {
					case <-ctx.Done():
					case <-time.After(50 * time.Millisecond):
					}
					since = time.Now() // had nothing to fetch, so it did not fail either
					continue
				}
				if !ok {
					return
				}
				had := s.partOf(i, p.Name)
				err := s.getChunk(ctx, clients[pi], p, i)
				s.finished(i, err != nil)
				if err == nil || s.partOf(i, p.Name) > had { // slow or often cut, but moving
					strikes, since = 0, time.Now()
				}
				if err == nil {
					continue
				}
				var no refusal
				if refused = errors.As(err, &no); refused {
					s.mu.Lock()
					s.attempts[i]++
					tries := s.attempts[i]
					s.mu.Unlock()
					if tries > 2*len(s.req.Peers)+2 {
						fail(fmt.Errorf("chunk %d failed too many times: %w", i, err))
						return
					}
				}
				var de diskError
				if errors.As(err, &de) { // this machine's disk, not the peer: asking again or elsewhere does not help
					fail(de.error)
					return
				}
				var be badData
				if errors.As(err, &be) {
					s.mu.Lock()
					if p.Name == s.listBy {
						s.bad[p.Name] = true // it contradicts its own list
					} else {
						s.suspect[p.Name] = true
					}
					s.mu.Unlock()
					break // never ask a peer that sent bad data again
				}
				strikes++
				select {
				case <-ctx.Done():
				case <-time.After(time.Duration(min(strikes, 6)) * 500 * time.Millisecond):
				}
			}
			s.mu.Lock()
			s.left[p.Name] = true
			s.mu.Unlock()
			aliveMu.Lock()
			alive--
			left := alive
			aliveMu.Unlock()
			s.mu.Lock()
			rest := len(s.pending)
			s.mu.Unlock()
			if left == 0 && rest > 0 && ctx.Err() == nil {
				fail(errors.New("no peer could deliver the remaining chunks"))
			}
		}(pi)
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

// stallLimit is how long a peer may send nothing before its chunk is asked for again.
var stallLimit = time.Minute

// giveUpAfter is how long the last peer may deliver nothing at all before the transfer fails.
var giveUpAfter = 90 * time.Second

// refusal is an answer other than the data, or from someone else: asking again soon brings the same.
type refusal struct{ error }

// partChunk is the beginning of a chunk that a cut connection left on the disk. Only the peer that sent it goes on
// from there, so that a wrong hash can still be blamed on one.
type partChunk struct {
	peer  string
	n     int64
	h     hash.Hash // of those bytes; nil without a hash list
	tries int       // connections this peer has used for it; one that went silent counts for more
	hands int       // how often it was taken from a peer and begun again
}

// triesHeld is how many connections a peer may use for a chunk it began before another peer may begin it again.
const triesHeld = 4

// partOf is how much of chunk i this peer has sent so far.
func (s *fetchState) partOf(i int, peer string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.partial[i]; p != nil && p.peer == peer {
		return p.n
	}
	return 0
}

// stallReader pushes the stall timer back whenever bytes arrive.
type stallReader struct {
	r io.Reader
	t *time.Timer
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.t.Reset(stallLimit)
	}
	return n, err
}

type badData struct{ msg string }

func (b badData) Error() string { return b.msg }

// diskError is a failed write of the copy on this machine.
type diskError struct{ error }

// localWriter remembers that it was the write that failed, not the read from the peer.
type localWriter struct {
	w    io.Writer
	room func() error // nil: the room is not watched
	err  error
}

func (l *localWriter) Write(p []byte) (int, error) {
	if l.room != nil {
		if l.err = l.room(); l.err != nil {
			return 0, l.err
		}
	}
	n, err := l.w.Write(p)
	if err != nil {
		l.err = err
	}
	return n, err
}

// room asks whether the disk still has room.
func (s *fetchState) room() error {
	if s.req.Room == nil {
		return nil
	}
	s.roomMu.Lock()
	defer s.roomMu.Unlock()
	return s.req.Room()
}

func (s *fetchState) getChunk(ctx context.Context, c *http.Client, p Peer, i int) error {
	s.mu.Lock()
	part := s.partial[i]
	if part == nil || part.peer != p.Name {
		hands := 0
		if part != nil {
			if hands = part.hands; part.n > 0 {
				hands++
			}
		}
		part = &partChunk{peer: p.Name, hands: hands}
		if s.hashes != nil {
			part.h = sha256.New()
		}
		if s.partial == nil {
			s.partial = map[int]*partChunk{}
		}
		s.partial[i] = part
	}
	part.tries++
	off := int64(i)*s.chunk + part.n
	size := min(s.chunk, s.req.Size-int64(i)*s.chunk)
	length := size - part.n
	s.mu.Unlock()
	// A peer that stops sending (suspended, or stuck on its disk) would hold this chunk for ever.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(stallLimit, func() {
		s.mu.Lock()
		part.tries += triesHeld // silence costs a lot of time: another peer may take over at once
		s.mu.Unlock()
		cancel()
	})
	defer stall.Stop()
	r, err := s.newReq(ctx, p, "/v1/file/"+s.req.ID)
	if err != nil {
		return err
	}
	r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+length-1))
	resp, err := c.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return refusal{fmt.Errorf("%s returned %s", p.Name, resp.Status)}
	}
	local := &localWriter{w: io.NewOffsetWriter(s.f, off), room: s.room}
	var w io.Writer = local
	if part.h != nil {
		w = io.MultiWriter(w, part.h)
	}
	n, err := io.Copy(w, &stallReader{r: io.LimitReader(resp.Body, length), t: stall})
	if local.err != nil {
		return diskError{local.err}
	}
	s.mu.Lock()
	if part.n += n; part.n == size || (err == nil && n != length) {
		delete(s.partial, i) // whole, or ended early without an error: not to be continued
	}
	s.mu.Unlock()
	if n != length {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	if part.h != nil && !strings.EqualFold(hex.EncodeToString(part.h.Sum(nil)), s.hashes[i]) {
		return badData{fmt.Sprintf("chunk %d from %s failed its hash", i, p.Name)}
	}
	s.mu.Lock()
	s.done[i] = true
	s.by[i] = p.Name
	s.doneSize += size
	done := s.doneSize
	fmt.Fprintf(s.log, "%d\n", i)
	s.mu.Unlock()
	if s.req.Progress != nil {
		// Workers finish in any order: report under pmu, and only a larger total, so the last call is the final size.
		s.pmu.Lock()
		if done > s.reported {
			s.reported = done
			s.req.Progress(done)
		}
		s.pmu.Unlock()
	}
	return nil
}
