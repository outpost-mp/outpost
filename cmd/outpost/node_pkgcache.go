package main

// Build caches for exec jobs that keep no job data on the node.
//
// Every task gets its own cache folder, <data>/cache/<task id>, used as the Go
// build and module cache and the npm, pip and Cargo cache. It is deleted when
// the task ends (the controller sends "cache.close"), after cacheScopeTTL
// without use, or at node start. A job sent without a task gets a cache of its
// own that goes when the job ends.
//
// Before a cache is deleted, the node copies verified third-party packages
// from it into a clean package store, <data>/package-store, so later tasks do
// not download them again:
//   - Go modules whose go.mod and zip hashes match the public checksum
//     database (sum.golang.org). The store is served to jobs as a read-only
//     file:// GOPROXY in front of the normal proxy, and the go command checks
//     each module again against go.sum and the checksum database when it uses it.
//   - npm tarballs that npm fetched from the public registry and whose hash is
//     the one the registry publishes for that version. A new task's npm cache
//     starts as a copy of these.
// Nothing built from the task's code is copied: not Go's build cache, not pip
// or Cargo, not anything else. The store is capped at pkgStoreMax, oldest
// files first, and can be cleared from the node card.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"outpost/internal/sandbox"
)

const (
	cacheScopeTTL = time.Hour
	pkgStoreMax   = int64(5) << 30
)

// sumDBURL is the Go checksum database the store trusts (tests point it at a stub).
var sumDBURL = "https://sum.golang.org"

// CacheClose ends a task's build cache on a node.
type CacheClose struct {
	Scope string `json:"scope"`
}

type cacheScope struct {
	active  int
	last    time.Time
	closing bool          // the task ended while a job still ran; retire on release
	ready   chan struct{} // closed once the folder is set up
}

func (n *Node) cacheRoot() string { return filepath.Join(n.dataDir, "cache") }
func (n *Node) pkgStoreDir() string {
	p := filepath.Join(n.dataDir, "package-store")
	if abs, err := filepath.Abs(p); err == nil {
		p = abs // GOPROXY and the sandbox rules need an absolute path
	}
	return p
}

// npmStoreDir holds the npm part of the store. Releases before the registry check kept any file from npm's
// cache in "npm"; sweepCaches deletes that folder.
func (n *Node) npmStoreDir() string { return filepath.Join(n.pkgStoreDir(), "npm-public") }

// acquireCache returns the build cache folder for a job and a func to call
// when the job ends.
func (n *Node) acquireCache(scope, jobID string) (string, func()) {
	oneShot := false
	if scope == "" || !validWSID(scope) {
		scope, oneShot = "job_"+jobID, true
	}
	dir := filepath.Join(n.cacheRoot(), scope)
	n.mu.Lock()
	if n.scopes == nil {
		n.scopes = map[string]*cacheScope{}
	}
	s := n.scopes[scope]
	fresh := s == nil
	if fresh {
		s = &cacheScope{ready: make(chan struct{})}
		n.scopes[scope] = s
	}
	s.active++
	s.last = time.Now()
	s.closing = false
	n.mu.Unlock()
	if fresh {
		_ = os.MkdirAll(dir, 0o700)
		if !oneShot { // a single command seldom runs npm; copying gigabytes for it is not worth it
			n.seedCache(dir)
		}
		close(s.ready)
	} else {
		<-s.ready
	}
	return dir, func() {
		n.mu.Lock()
		s.active--
		s.last = time.Now()
		done := s.active == 0 && (oneShot || s.closing)
		gone := ""
		if done && n.scopes[scope] == s {
			delete(n.scopes, scope)
			gone = retireName(dir)
		}
		n.mu.Unlock()
		if gone != "" {
			go n.retireCache(gone)
		}
	}
}

// closeCacheScope ends a task's cache: now, or when its last job ends.
func (n *Node) closeCacheScope(scope string) {
	if !validWSID(scope) {
		return
	}
	n.mu.Lock()
	s := n.scopes[scope]
	if s != nil && s.active > 0 {
		s.closing = true
		n.mu.Unlock()
		return
	}
	delete(n.scopes, scope)
	gone := retireName(filepath.Join(n.cacheRoot(), scope))
	n.mu.Unlock()
	if gone != "" {
		go n.retireCache(gone)
	}
}

// retireName moves a cache folder that is about to be retired to a name of its own and returns it ("" when
// there is no folder). Call it with n.mu held, in the same step that removes the scope: retiring takes
// seconds to minutes (checksum lookups, then the delete), and a new run of the same task that starts
// meanwhile gets a fresh folder under the scope's name instead of one that is deleted under it. Where the
// rename fails (a file still open on Windows) the folder is retired under its own name, as before. A
// renamed folder left by a crash is retired by sweepCaches at the next start.
func retireName(dir string) string {
	if _, err := os.Lstat(dir); err != nil {
		return ""
	}
	gone := dir + ".gone-" + randHex(4)
	if os.Rename(dir, gone) == nil {
		return gone
	}
	return dir
}

// expireCacheScopes retires caches no job used for cacheScopeTTL (a task whose
// end the node never heard about).
func (n *Node) expireCacheScopes() {
	n.mu.Lock()
	var old []string
	for id, s := range n.scopes {
		if s.active == 0 && time.Since(s.last) > cacheScopeTTL {
			delete(n.scopes, id)
			if gone := retireName(filepath.Join(n.cacheRoot(), id)); gone != "" {
				old = append(old, gone)
			}
		}
	}
	n.mu.Unlock()
	for _, dir := range old {
		n.retireCache(dir)
	}
}

// sweepCaches runs at node start: it removes the shared cache older versions
// kept and retires every task cache left from before the restart.
func (n *Node) sweepCaches() {
	if _, err := os.Stat(n.sandboxCacheDir()); err == nil {
		removeTree(n.sandboxCacheDir())
		log.Printf("removed the old shared build cache %s", n.sandboxCacheDir())
	}
	n.storeMu.Lock()
	rebuildGoLists(n.pkgStoreDir()) // older versions kept the lists where they hid newer versions (sandbox.GoProxy)
	old := filepath.Join(n.pkgStoreDir(), "npm")
	if _, err := os.Stat(old); err == nil {
		removeTree(old)
		log.Printf("removed the npm packages an older version kept without checking them (%s)", old)
	}
	_ = filepath.WalkDir(n.pkgStoreDir(), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && strings.HasSuffix(p, ".tmp") {
			_ = os.Remove(p) // a copy cut off by a crash
		}
		return nil
	})
	n.storeMu.Unlock()
	for _, dir := range n.cachesLeft() {
		n.retireCache(dir)
	}
	n.storeSize()
}

// cachesLeft takes the task caches from before the restart out of use, all in one step, and returns their folders. The
// one of a job that has started meanwhile stays: a task that was interrupted goes on with its old cache.
func (n *Node) cachesLeft() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var left []string
	entries, _ := os.ReadDir(n.cacheRoot())
	for _, e := range entries {
		dir := filepath.Join(n.cacheRoot(), e.Name())
		if n.scopes[e.Name()] != nil {
			continue
		}
		if !strings.Contains(e.Name(), ".gone-") { // else it has been taken out of use already
			dir = retireName(dir)
		}
		if dir != "" {
			left = append(left, dir)
		}
	}
	return left
}

// wipeCaches deletes every cache and the package store (node removed).
func (n *Node) wipeCaches() {
	n.storeMu.Lock()
	defer n.storeMu.Unlock()
	removeTree(n.cacheRoot())
	removeTree(n.pkgStoreDir())
	removeTree(n.sandboxCacheDir())
	removeTree(n.kvDir()) // chat caches (node_kvcache.go): sealed, but this node is leaving
	n.forgetAttached()    // an attached server's address and the key typed for it (node_engine.go)
}

// joinedAsPath names the file that says which join the node's kept things belong to (the node's id).
func (n *Node) joinedAsPath() string { return filepath.Join(n.dataDir, "joined-as") }

// leaveOldCluster runs when the node starts. A node that was joined to another controller since it last ran (the
// tray's "Join a different controller", or the install or node command with a new join code) has left a cluster
// without being removed from it, so nothing wiped what that cluster left here. It is wiped now, as it is for a
// removed node: the task caches, the chats' saved caches (sealed, and their keys stay with the old controller, so
// they would only take room until they are a month old), the key an admin of the old cluster typed for an attached
// server, and the model and memory lending the old controller had set up. Models stay. A second join at the same
// controller keeps the node's id, and nothing is wiped then.
//
// The same check at the next start covers a start that was cut off half way: the file is written last.
func (n *Node) leaveOldCluster() {
	n.fpMu.Lock()
	id, unsure := n.cfg.NodeID, n.otherCfg != nil
	n.fpMu.Unlock()
	if id == "" || unsure { // unsure: the two copies of node.json differ, and the controller has yet to say which one holds
		return
	}
	was, err := os.ReadFile(n.joinedAsPath())
	old := strings.TrimSpace(string(was))
	if old == id {
		return
	}
	if err == nil && old != "" { // an empty file says as little as none // no file: the first start with this check, and nothing says there was another join
		log.Printf("this node has joined another controller since it last ran: removing what the cluster it left kept here (task caches, saved chat caches, a key typed for an attached server); models stay")
		n.wipeCaches()
		n.saveAutoload(nil)
		_ = os.Remove(n.rpcConfigPath())
		_ = os.RemoveAll(n.rpcCacheDir())
		n.ext.reload()
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("%s could not be read: %v", n.joinedAsPath(), explainErr(err))
		return
	}
	if err := writeFileAtomic(n.joinedAsPath(), []byte(id+"\n"), 0o600); err != nil {
		log.Printf("%s could not be written: %v", n.joinedAsPath(), explainErr(err))
	}
}

// retireCache copies the verified packages out of a task cache, then deletes it.
func (n *Node) retireCache(dir string) {
	n.storeMu.Lock()
	defer n.storeMu.Unlock()
	goN := promoteGoModules(filepath.Join(dir, "gomod"), filepath.Join(n.pkgStoreDir(), "go"))
	npmN := promoteNPM(filepath.Join(dir, "npm", "_cacache"), n.npmStoreDir())
	if goN+npmN > 0 {
		capStore(n.pkgStoreDir(), pkgStoreMax)
		log.Printf("package store: added %d Go and %d npm files from %s", goN, npmN, filepath.Base(dir))
	}
	removeTree(dir)
	n.setStoreBytes(dirSize(n.pkgStoreDir()))
}

// clearPackageStore empties the store ("Clear" on the node card).
func (n *Node) clearPackageStore() {
	n.storeMu.Lock()
	removeTree(n.pkgStoreDir())
	n.storeMu.Unlock()
	n.setStoreBytes(0)
	log.Printf("package store cleared from the web UI")
}

func (n *Node) setStoreBytes(b int64) {
	n.mu.Lock()
	n.storeBytes = b
	n.mu.Unlock()
}

func (n *Node) storeSize() {
	n.storeMu.Lock()
	b := dirSize(n.pkgStoreDir())
	n.storeMu.Unlock()
	n.setStoreBytes(b)
}

// seedCache gives a new task cache the store's npm packages (a copy, so a job
// cannot change the store). It takes no lock, so a job never waits for a
// promotion that is checking hashes; the store only gains files by rename,
// and a file the size cap removes mid-copy is just skipped.
func (n *Node) seedCache(dir string) {
	_ = os.MkdirAll(filepath.Join(n.pkgStoreDir(), "go"), 0o755)
	src := filepath.Join(n.npmStoreDir(), "content-v2")
	if _, err := os.Stat(src); err == nil {
		if err := copyTree(src, filepath.Join(dir, "npm", "_cacache", "content-v2")); err != nil {
			log.Printf("package store: seeding npm cache: %v", explainErr(err))
		}
	}
}

// cacheEnv is the environment that points a job without the sandbox at its
// task cache and the store. (The sandbox sets the same through its policy.)
func (n *Node) cacheEnv(dir string, network bool) []string {
	env := []string{
		"GOCACHE=" + filepath.Join(dir, "go-build"),
		"GOPATH=" + filepath.Join(dir, "gopath"), "GOMODCACHE=" + filepath.Join(dir, "gomod"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "xdg"), // not CARGO_HOME: ~/.cargo may hold the settings for a private registry
		"npm_config_cache=" + filepath.Join(dir, "npm"),
		"PIP_CACHE_DIR=" + filepath.Join(dir, "pip"),
		"UV_CACHE_DIR=" + filepath.Join(dir, "uv"), "UV_PYTHON_INSTALL_DIR=" + filepath.Join(dir, "uv-python"),
		"UV_LINK_MODE=copy", "UV_PYTHON_PREFERENCE=system",
	}
	env = append(env, sandbox.QuietEnv...) // the same opt-outs a sandboxed command gets
	if px := sandbox.GoProxy(n.pkgStoreDir(), os.Getenv("GOPROXY"), network); px != "" {
		env = append(env, "GOPROXY="+px)
	}
	return env
}

// ---- Go modules ----

// promoteGoModules copies modules from a task's module cache into the store's
// proxy layout when the checksum database vouches for them. It returns the
// number of files added.
func promoteGoModules(modCache, store string) int {
	if v := os.Getenv("GOSUMDB"); v != "" && v != "sum.golang.org" {
		return 0 // a custom or disabled checksum database: nothing to check against
	}
	dl := filepath.Join(modCache, "cache", "download")
	if _, err := os.Stat(dl); err != nil {
		return 0
	}
	private := os.Getenv("GONOSUMDB")
	if private == "" {
		private = os.Getenv("GOPRIVATE")
	}
	added := 0
	offline := false
	_ = filepath.WalkDir(dl, func(p string, d fs.DirEntry, err error) error {
		if err != nil || offline || !d.IsDir() || d.Name() != "@v" {
			return nil
		}
		rel, _ := filepath.Rel(dl, filepath.Dir(p))
		escPath := filepath.ToSlash(rel)
		modPath, ok := unescapeModPath(escPath)
		if !ok || matchGlobs(private, modPath) {
			return filepath.SkipDir
		}
		files, _ := os.ReadDir(p)
		for _, f := range files {
			escVer, ok := strings.CutSuffix(f.Name(), ".mod")
			if !ok || f.IsDir() {
				continue
			}
			ver, ok := unescapeModPath(escVer)
			if !ok || strings.ContainsAny(ver, "/\\\n ") {
				continue
			}
			n, err := promoteGoVersion(p, filepath.Join(store, filepath.FromSlash(escPath), "@v"), modPath, escPath, ver, escVer)
			if err != nil {
				log.Printf("package store: %s@%s not kept: %v", modPath, ver, explainErr(err))
				if errors.Is(err, errSumDBDown) {
					offline = true
					return filepath.SkipAll
				}
			}
			added += n
		}
		return filepath.SkipDir
	})
	if added > 0 {
		rebuildGoLists(filepath.Dir(store))
	}
	return added
}

var errSumDBDown = errors.New("checksum database unreachable")

func promoteGoVersion(srcV, dstV, modPath, escPath, ver, escVer string) (int, error) {
	modSrc := filepath.Join(srcV, escVer+".mod")
	zipSrc := filepath.Join(srcV, escVer+".zip")
	modDst := filepath.Join(dstV, escVer+".mod")
	zipDst := filepath.Join(dstV, escVer+".zip")
	haveZip := isPlainFile(zipSrc)
	needMod := !fileExists(modDst)
	needZip := haveZip && !fileExists(zipDst)
	if !needMod && !needZip {
		touch(modDst)
		if haveZip {
			touch(zipDst)
		}
		return 0, nil
	}
	sums, err := sumLookup(escPath, escVer)
	if err != nil {
		return 0, err
	}
	added := 0
	if needMod {
		b, err := readPlainFile(modSrc, maxGoMod)
		if err != nil {
			return 0, err
		}
		if h := hash1Bytes("go.mod", b); h != sums[modPath+" "+ver+"/go.mod"] {
			return 0, fmt.Errorf("go.mod hash %s does not match the checksum database", h)
		}
		if err := os.MkdirAll(dstV, 0o755); err != nil {
			return 0, err
		}
		if err := writeAtomic(modDst, b); err != nil {
			return 0, err
		}
		info, _ := json.Marshal(map[string]string{"Version": ver})
		_ = writeAtomic(filepath.Join(dstV, escVer+".info"), info)
		added++
	}
	if needZip {
		err := copyFileChecked(zipSrc, zipDst, maxPackage, func(tmp string) error {
			h, err := hashZip(tmp)
			if err == nil && h != sums[modPath+" "+ver] {
				err = fmt.Errorf("zip hash %s does not match the checksum database", h)
			}
			return err
		})
		if err != nil {
			return added, err
		}
		added++
	}
	return added, nil
}

// sumLookup asks the checksum database for a module version's hashes, keyed
// "path version" (the zip) and "path version/go.mod".
func sumLookup(escPath, escVer string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", sumDBURL+"/lookup/"+escPath+"@"+escVer, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSumDBDown, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("checksum database: %s", httpSays(resp.StatusCode))
	}
	sums := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 64<<10))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 3 && strings.HasPrefix(f[2], "h1:") {
			sums[f[0]+" "+f[1]] = f[2]
		}
	}
	return sums, nil
}

// hash1 is the go command's "h1:" hash of a set of files (dirhash.Hash1).
func hash1(names []string, open func(string) (io.ReadCloser, error)) (string, error) {
	names = append([]string(nil), names...)
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		if strings.Contains(name, "\n") {
			return "", errors.New("file name with a newline")
		}
		r, err := open(name)
		if err != nil {
			return "", err
		}
		hf := sha256.New()
		_, err = io.Copy(hf, r)
		r.Close()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%x  %s\n", hf.Sum(nil), name)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

func hash1Bytes(name string, b []byte) string {
	h, _ := hash1([]string{name}, func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(string(b))), nil
	})
	return h
}

// hashZip is dirhash.HashZip: the h1 hash of every file in a module zip.
func hashZip(p string) (string, error) {
	if n, err := zipEntries(p); err != nil {
		return "", err
	} else if n > maxModFiles {
		return "", errPackageTooBig
	}
	z, err := zip.OpenReader(p)
	if err != nil {
		return "", err
	}
	defer z.Close()
	files := map[string]*zip.File{}
	var names []string
	for _, f := range z.File {
		if _, dup := files[f.Name]; dup {
			return "", errors.New("duplicate file in zip")
		}
		files[f.Name] = f
		names = append(names, f.Name)
	}
	left := &io.LimitedReader{N: maxPackage + 1} // unpacked size of the whole zip: a few KB can unpack to many GB
	return hash1(names, func(name string) (io.ReadCloser, error) {
		rc, err := files[name].Open()
		if err != nil {
			return nil, err
		}
		left.R = rc
		return struct {
			io.Reader
			io.Closer
		}{readerFunc(func(b []byte) (int, error) {
			n, err := left.Read(b)
			if left.N <= 0 {
				return n, errPackageTooBig
			}
			return n, err
		}), rc}, nil
	})
}

// zipEntries counts the file headers in a zip without reading them into memory, as opening it does: 500 MB of empty
// entries would take more than a small node has. The number the zip itself gives cannot be trusted.
func zipEntries(p string) (int, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sig := []byte("PK\x01\x02")
	buf := make([]byte, 1<<20)
	n, kept := 0, 0
	for {
		r, err := f.Read(buf[kept:])
		b := buf[:kept+r]
		n += bytes.Count(b, sig)
		kept = copy(buf, b[max(0, len(b)-len(sig)+1):]) // one may be cut in two
		if err == io.EOF {
			return n, nil
		} else if err != nil {
			return 0, err
		}
	}
}

// unescapeModPath undoes the module cache's case encoding ("!a" is "A").
func unescapeModPath(s string) (string, bool) {
	var b strings.Builder
	bang := false
	for _, r := range s {
		switch {
		case bang:
			if r < 'a' || r > 'z' {
				return "", false
			}
			b.WriteRune(r - 'a' + 'A')
			bang = false
		case r == '!':
			bang = true
		case r >= 'A' && r <= 'Z':
			return "", false
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), !bang && s != ""
}

// matchGlobs reports whether a module path matches GOPRIVATE-style patterns
// (comma separated globs, each matching a leading run of path elements).
func matchGlobs(globs, target string) bool {
	for _, g := range strings.Split(globs, ",") {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		n := strings.Count(g, "/")
		prefix := target
		for i := 0; i < len(target); i++ {
			if target[i] == '/' {
				if n == 0 {
					prefix = target[:i]
					break
				}
				n--
			}
		}
		if n > 0 {
			continue
		}
		if ok, _ := path.Match(g, prefix); ok {
			return true
		}
	}
	return false
}

// rebuildGoLists writes each module's @v/list from the versions the store (go) holds and
// drops .info and .zip files whose .mod is gone (after the size cap). The lists go to a folder of their own
// (go-lists), which only a command without the network is shown (sandbox.GoProxy).
func rebuildGoLists(storeDir string) {
	store, lists := filepath.Join(storeDir, "go"), filepath.Join(storeDir, sandbox.GoLists)
	_ = filepath.WalkDir(store, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || d.Name() != "@v" {
			return nil
		}
		_ = os.Remove(filepath.Join(p, "list"))
		rel, _ := filepath.Rel(store, p)
		list := filepath.Join(lists, rel, "list")
		files, _ := os.ReadDir(p)
		have := map[string]bool{}
		for _, f := range files {
			if v, ok := strings.CutSuffix(f.Name(), ".mod"); ok {
				have[v] = true
			}
		}
		var vers []string
		for _, f := range files {
			name := f.Name()
			ext := filepath.Ext(name)
			v := strings.TrimSuffix(name, ext)
			switch ext {
			case ".mod":
				if uv, ok := unescapeModPath(v); ok {
					vers = append(vers, uv)
				}
			case ".info", ".zip":
				if !have[v] {
					_ = os.Remove(filepath.Join(p, name))
				}
			}
		}
		sort.Strings(vers)
		if len(vers) == 0 {
			_ = os.RemoveAll(filepath.Dir(list))
			return filepath.SkipDir
		}
		// The go command asks the proxy that gave it the list for the version it picks, too, but not for the files.
		infos, _ := os.ReadDir(filepath.Dir(list))
		for _, f := range infos {
			if v, ok := strings.CutSuffix(f.Name(), ".info"); ok && !have[v] {
				_ = os.Remove(filepath.Join(filepath.Dir(list), f.Name()))
			}
		}
		for v := range have {
			if f := filepath.Join(filepath.Dir(list), v+".info"); !fileExists(f) {
				_ = copyFileAtomic(filepath.Join(p, v+".info"), f)
			}
		}
		_ = writeAtomic(list, []byte(strings.Join(vers, "\n")+"\n"))
		return filepath.SkipDir
	})
}

// ---- npm ----

// npmRegistry is the public npm registry (tests point it at a stub).
var npmRegistry = "https://registry.npmjs.org"

// npmKeyPrefix starts the cache key of every package npm fetched from the public registry. A package from
// another registry, a git dependency or the registry's own answers have other keys.
const npmKeyPrefix = "make-fetch-happen:request-cache:https://registry.npmjs.org/"

const npmLookupsAtOnce = 8

// npmTarball is a package tarball that npm's cache index names.
type npmTarball struct {
	path   string // "is-odd" or "@types/ms"
	ver    string
	digest string // hex SHA-512
}

func (t npmTarball) file() string {
	return filepath.Join("content-v2", "sha512", t.digest[:2], t.digest[2:4], t.digest[4:])
}

// parseNPMKey reads "[@scope/]name/-/name-1.2.3.tgz".
func parseNPMKey(key string) (pkg, ver string, ok bool) {
	rest, ok := strings.CutPrefix(key, npmKeyPrefix)
	if !ok {
		return "", "", false
	}
	rest = strings.Replace(strings.Replace(rest, "%2f", "/", 1), "%2F", "/", 1) // @types%2fms
	pkg, file, ok := strings.Cut(rest, "/-/")
	if !ok || strings.ContainsAny(rest, "?#% \\") || strings.Contains(rest, "..") {
		return "", "", false
	}
	base := pkg
	if strings.HasPrefix(pkg, "@") {
		_, base, ok = strings.Cut(pkg, "/")
	}
	if !ok || base == "" || strings.Contains(base, "/") {
		return "", "", false
	}
	ver, ok = strings.CutPrefix(file, base+"-")
	if ok {
		ver, ok = strings.CutSuffix(ver, ".tgz")
	}
	return pkg, ver, ok && ver != "" && !strings.Contains(ver, "/")
}

// npmIndexed lists the public packages a cache's index names. Index files hold lines of
// "<hash>\t<json>"; the command may have written anything in them, so this only says what to ask about.
func npmIndexed(cacache string) []npmTarball {
	var out []npmTarball
	seen := map[npmTarball]bool{}
	_ = filepath.WalkDir(filepath.Join(cacache, "index-v5"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		b, err := readPlainFile(p, 4<<20)
		if err != nil {
			return nil
		}
		for _, line := range strings.Split(string(b), "\n") {
			_, js, ok := strings.Cut(line, "\t")
			var e struct {
				Key       string `json:"key"`
				Integrity string `json:"integrity"`
			}
			if !ok || json.Unmarshal([]byte(js), &e) != nil {
				continue
			}
			t := npmTarball{digest: sha512Hex(e.Integrity)}
			if t.path, t.ver, ok = parseNPMKey(e.Key); ok && t.digest != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
		return nil
	})
	return out
}

// sha512Hex is the SHA-512 of an "sha512-<base64> ..." integrity string as hex, "" when it has none.
func sha512Hex(integrity string) string {
	for _, f := range strings.Fields(integrity) {
		if v, ok := strings.CutPrefix(f, "sha512-"); ok {
			if b, err := base64.StdEncoding.DecodeString(v); err == nil && len(b) == sha512.Size {
				return hex.EncodeToString(b)
			}
		}
	}
	return ""
}

// npmRefused holds what the registry did not vouch for, so that each later task with the same private or
// very old package does not ask (and log) again. It lasts until the node restarts.
var npmRefused sync.Map // npmTarball -> true

var errNPMDown = errors.New("npm registry unreachable")
var errNPMUnknown = errors.New("not on the public npm registry")

// npmPublished asks the public registry, without any sign-in, for the hash it publishes for a version.
func npmPublished(pkg, ver string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", npmRegistry+"/"+strings.Replace(pkg, "/", "%2f", 1)+"/"+url.PathEscape(ver), nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errNPMDown, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 || resp.StatusCode >= 500 {
		return "", fmt.Errorf("%w: %s", errNPMDown, httpSays(resp.StatusCode))
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("%w: %s", errNPMUnknown, httpSays(resp.StatusCode))
	}
	var v struct {
		Dist struct {
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&v); err != nil {
		return "", fmt.Errorf("npm registry: %w", err)
	}
	return sha512Hex(v.Dist.Integrity), nil
}

// promoteNPM copies the tarballs this cache fetched from the public npm registry into the store, when the
// registry publishes the same hash for that version to anyone who asks. A private package, one from another
// registry or a git address, and anything else a command put in the cache fails that and is not kept.
func promoteNPM(cacache, storeCacache string) int {
	var ask []npmTarball
	for _, t := range npmIndexed(cacache) {
		if dst := filepath.Join(storeCacache, t.file()); fileExists(dst) {
			touch(dst) // the index names what this task fetched, not what it was seeded with
		} else if _, no := npmRefused.Load(t); !no && isPlainFile(filepath.Join(cacache, t.file())) {
			ask = append(ask, t)
		}
	}
	var added atomic.Int32
	var down atomic.Bool
	var wg sync.WaitGroup
	next := make(chan npmTarball)
	for range min(npmLookupsAtOnce, len(ask)) {
		wg.Go(func() {
			for t := range next {
				if down.Load() {
					continue
				}
				err := keepNPM(cacache, storeCacache, t)
				if err == nil {
					added.Add(1)
					continue
				}
				if errors.Is(err, errNPMUnknown) {
					npmRefused.Store(t, true)
				}
				if !errors.Is(err, errNPMDown) || down.CompareAndSwap(false, true) { // once when it is down
					log.Printf("package store: %s@%s not kept: %v", t.path, t.ver, explainErr(err))
				}
			}
		})
	}
	for _, t := range ask {
		next <- t
	}
	close(next)
	wg.Wait()
	return int(added.Load())
}

func keepNPM(cacache, storeCacache string, t npmTarball) error {
	want, err := npmPublished(t.path, t.ver)
	if err != nil {
		return err
	}
	if want != t.digest {
		npmRefused.Store(t, true)
		return errors.New("its hash is not the one the npm registry publishes")
	}
	return copyFileChecked(filepath.Join(cacache, t.file()), filepath.Join(storeCacache, t.file()), maxPackage, func(tmp string) error {
		f, err := os.Open(tmp)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha512.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != t.digest {
			return errors.New("its content does not match its hash")
		}
		return nil
	})
}

// ---- store size cap and file helpers ----

// capStore deletes the oldest files until the store is under max (to 90% of it).
func capStore(store string, max int64) {
	type entry struct {
		p    string
		size int64
		mod  time.Time
	}
	var all []entry
	var total int64
	_ = filepath.WalkDir(store, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, e := d.Info(); e == nil {
				all = append(all, entry{p, info.Size(), info.ModTime()})
				total += info.Size()
			}
		}
		return nil
	})
	if total <= max {
		return
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mod.Before(all[j].mod) })
	for _, e := range all {
		if total <= max*9/10 {
			break
		}
		if os.Remove(e.p) == nil {
			total -= e.size
		}
	}
	rebuildGoLists(store)
}

func touch(p string) { now := time.Now(); _ = os.Chtimes(p, now, now) }

func writeAtomic(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func copyFileAtomic(src, dst string) error {
	return copyFileChecked(src, dst, math.MaxInt64-1, nil)
}

// The go command refuses larger ones too.
const (
	maxGoMod   = 16 << 20
	maxPackage = 500 << 20 // a module zip, packed and unpacked; also used for npm's
)

var maxModFiles = 200000 // more files than any real module has; a test lowers it

var errPackageTooBig = errors.New("larger than any real package")

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// isPlainFile is false for links, pipes and devices.
func isPlainFile(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

// openPlainFile opens a file that a sandboxed command left behind. The node reads it outside the sandbox, so what
// is there may be anything: opening a named pipe waits forever, and a link can lead to a file without an end.
func openPlainFile(p string, max int64) (*os.File, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a plain file")
	}
	if st.Size() > max {
		return nil, errPackageTooBig
	}
	f, err := os.OpenFile(p, os.O_RDONLY|openNoWait, 0) // a pipe put there just now must not hold this up either
	if err != nil {
		return nil, err
	}
	if now, err := f.Stat(); err != nil || !os.SameFile(st, now) {
		f.Close()
		return nil, errors.New("replaced while it was opened")
	}
	return f, nil
}

func readPlainFile(p string, max int64) ([]byte, error) {
	f, err := openPlainFile(p, max)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		err = errPackageTooBig
	}
	return b, err
}

// copyFileChecked copies src and puts the copy in place only if check accepts it. Checking the copy, not
// the source, means nothing can change it in between. src must be a plain file of at most max bytes.
func copyFileChecked(src, dst string, max int64, check func(tmp string) error) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := openPlainFile(src, max)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + "." + randHex(4) + ".tmp" // npm packages are kept several at once
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(in, max+1))
	if err == nil && n > max {
		err = errPackageTooBig
	}
	if err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if check != nil {
		if err := check(tmp); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return os.Rename(tmp, dst)
}

// copyTree copies the regular files of a package cache from src to dst (no symlinks), skipping unfinished
// ones (.tmp) and files that disappear meanwhile. It returns the first other error. Project files go through
// copyProjectFiles.
func copyTree(src, dst string) error {
	var first error
	_ = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		if err := copyFileAtomic(p, filepath.Join(dst, rel)); err != nil && first == nil {
			// A file that went away meanwhile is no fault. Asked of the file itself: Windows says "not found" for a bad target, too.
			if _, gone := os.Lstat(p); gone == nil {
				first = err
			}
		}
		return nil
	})
	return first
}

// removeTree deletes a folder even when the go command made parts of it
// read-only (the module cache does).
func removeTree(p string) {
	if err := deleteTree(p); err != nil {
		log.Printf("could not delete %s: %v", p, explainErr(err))
	}
}

// makeWritable gives this account the rights to delete everything in a folder. Not fs.WalkDir over root.FS(): that refuses
// names that are not valid UTF-8, which an unpacked archive can have.
func makeWritable(root *os.Root, dir string) {
	f, err := root.Open(dir)
	if err != nil {
		return
	}
	entries, _ := f.ReadDir(-1)
	f.Close()
	for _, e := range entries {
		q := filepath.Join(dir, e.Name())
		switch {
		case e.IsDir():
			_ = root.Chmod(q, 0o700)
			makeWritable(root, q)
		case runtime.GOOS == "windows" && e.Type().IsRegular(): // only there does the file's own mark count
			_ = root.Chmod(q, 0o600)
		}
	}
}

// deleteTree deletes a folder and everything in it, also what a command made read-only. A command may have left links
// in it that lead anywhere, so the rights are changed through os.Root, which stays inside the folder.
func deleteTree(p string) error {
	if os.RemoveAll(p) == nil {
		return nil
	}
	if st, err := os.Lstat(p); err == nil && st.IsDir() {
		_ = os.Chmod(p, 0o700) // before it is opened
		if root, err := os.OpenRoot(p); err == nil {
			makeWritable(root, ".")
			root.Close()
		}
	}
	return os.RemoveAll(p)
}
