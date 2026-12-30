package main

// Moving job files between the controller and a node. Small files travel
// inline in the job messages. Files over inlineMax move as blobs: inputs are
// downloaded by the node from the controller (fetchFile, SHA-256 checked,
// resumable), and collected outputs stay in the job's workspace until the
// controller fetches them from the node's peer server in hash-checked chunks
// (package transfer), then closes the workspace.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// maxJobFiles caps the blob bytes moved in either direction for one job.
const maxJobFiles = 2 << 30

// stoppedStatus is how a job ends whose context is over, "" while it is not.
func stoppedStatus(ctx context.Context) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timed_out"
	case ctx.Err() != nil:
		return "cancelled"
	}
	return ""
}

func (n *Node) writeInputs(ctx context.Context, dir, jobID string, inputs []FileEntry) *ErrInfo {
	var blobs int64
	for _, f := range inputs {
		p, err := safeJoin(dir, f.Path)
		if err != nil {
			return err.(*ErrInfo)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return errf("disk_full", true, "%v", err)
		}
		if f.Blob {
			if blobs += f.Bytes; blobs > maxJobFiles {
				return errf("too_large", false, "the input files are larger than %d bytes together: remove big files from the project or task", int64(maxJobFiles))
			}
			if free := diskLeft(dir); free > 0 && uint64(f.Bytes) > free {
				return errf("disk_full", true, "not enough disk space for %s", f.Path)
			}
			u := "/v1/jobs/" + url.PathEscape(jobID) + "/inputs?path=" + url.QueryEscape(f.Path)
			if err := n.fetchFileWatched(ctx, u, p, f.SHA256, f.Bytes, nil, nil, disconnectGrace); err != nil {
				return errf("fetch_failed", true, "file %s: %v", f.Path, err)
			}
			if f.Extract {
				size, e := unpackInputs(dir, p, maxJobFiles-blobs+f.Bytes)
				if e != nil {
					return e
				}
				blobs += size - f.Bytes
			} else if f.Mode == execMode {
				if err := os.Chmod(p, 0o755); err != nil {
					return errf("disk_full", true, "%v", err)
				}
			}
			continue
		}
		data, err := base64.StdEncoding.DecodeString(f.InlineB64)
		if err != nil {
			return errf("bad_request", false, "file %s: bad base64", f.Path)
		}
		sum := sha256.Sum256(data)
		if f.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(sum[:]), f.SHA256) {
			return errf("checksum_mismatch", true, "file %s arrived damaged (its SHA-256 differs): try again", f.Path)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			return errf("disk_full", true, "%v", err)
		}
		if f.Mode == execMode {
			if err := os.Chmod(p, 0o755); err != nil {
				return errf("disk_full", true, "%v", err)
			}
		}
	}
	return nil
}

// collectFiles gathers the files matching patterns. Small ones are returned
// inline; larger ones are hashed and registered for the controller to fetch.
func (n *Node) collectFiles(dir, jobID string, patterns []string) ([]FileEntry, *ErrInfo) {
	out := []FileEntry{}
	seen := map[string]bool{}
	var inline, blobs, sent int64 // sent: the list as it goes in the message; thousands of tiny files are mostly names and hashes
	entrySize := func(f FileEntry, inlined int64) int64 {
		b, _ := json.Marshal(f)
		return int64(len(b)+len(`,,"inline_b64":""`)) + (inlined+2)/3*4
	}
	for _, pat := range patterns {
		// The pattern is checked as text (glob characters cannot be resolved as a path on Windows),
		// then every match with its links resolved.
		if _, err := safeJoinLexical(dir, pat); err != nil {
			return out, err.(*ErrInfo)
		}
		// Looked for from inside the folder: brackets in the folder's own path are no pattern.
		matches, _ := fs.Glob(os.DirFS(dir), path.Clean(filepath.ToSlash(pat)))
		for _, m := range matches {
			m = filepath.Join(dir, filepath.FromSlash(m))
			if !withinRootResolved(dir, m) {
				return out, errf("path_denied", false, "pattern %q leaves the workspace through a link", pat)
			}
			info, err := os.Lstat(m)
			if err != nil || !info.Mode().IsRegular() || seen[m] {
				continue
			}
			rel, _ := filepath.Rel(dir, m)
			rel = filepath.ToSlash(rel)
			entry := FileEntry{Path: rel, SHA256: strings.Repeat("0", 2*sha256.Size), Bytes: info.Size()}
			size := entrySize(entry, info.Size())
			// Small files past the inline total go the same way as big ones, where the node can serve them.
			if info.Size() > inlineMax || ((inline+info.Size() > collectCap || sent+size > collectInline) && n.peerInfo() != nil) {
				if n.peerInfo() == nil {
					return out, errf("collect_too_large", false, "%s is %d bytes and this node is not sharing files (peer server is off)", rel, info.Size())
				}
				if blobs += info.Size(); blobs > maxJobFiles {
					return out, errf("collect_too_large", false, "the files to bring back are larger than %d bytes together: make the artifact patterns narrower", int64(maxJobFiles))
				}
				sum, err := hashFile(m)
				if err != nil {
					return out, errf("collect_failed", true, "%s: %v", rel, err)
				}
				seen[m] = true
				entry.SHA256, entry.Blob = sum, true
				if sent += entrySize(entry, 0); sent > collectEntries {
					return out, errf("collect_too_large", false, "there are too many files to bring back: make the artifact patterns narrower")
				}
				n.mu.Lock()
				if n.artifacts == nil {
					n.artifacts = map[string]string{}
				}
				n.artifacts[jobID+"/"+rel] = m
				n.mu.Unlock()
				out = append(out, entry)
				continue
			}
			inline += info.Size()
			if sent += size; inline > collectCap || sent > collectEntries {
				return out, errf("collect_too_large", false, "the small files to bring back are larger than %d bytes together: make the artifact patterns narrower", collectCap)
			}
			data, err := os.ReadFile(m)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(data)
			seen[m] = true
			entry.SHA256, entry.Bytes, entry.InlineB64 = hex.EncodeToString(sum[:]), int64(len(data)), base64.StdEncoding.EncodeToString(data)
			out = append(out, entry)
		}
	}
	return out, nil
}

// withoutContent is a report that is too large for the controller, made small. The controller would close the connection
// on it, and a report that is kept until it is confirmed (link.go) would then be sent again after every reconnect, for
// ever. False: it says nothing without its content.
func withoutContent(body any) (any, bool) {
	switch v := body.(type) {
	case JobResult:
		return JobResult{JobID: v.JobID, Status: "failed", Files: []FileEntry{}, StartedAt: v.StartedAt, EndedAt: v.EndedAt,
			Error: errf("result_too_large", false, "the job's result is too large to send to the controller: have it bring back fewer files or less output")}, true
	case OpStatus:
		v.Error, v.Detail, v.BadPeers = shortText(v.Error, 4000), shortText(v.Detail, 4000), nil
		return v, true
	case UpdateStatus:
		v.Error = shortText(v.Error, 4000)
		return v, true
	}
	return nil, false
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// artifactWorkspace is the workspace that a collected file (its key in Node.artifacts, and its path) is in. Several jobs
// can share one, so the job's own is only the answer for a file that is in none.
func (n *Node) artifactWorkspace(key, p string) string {
	if rel, err := filepath.Rel(n.workRoot, p); err == nil {
		if ws, _, in := strings.Cut(filepath.ToSlash(rel), "/"); in && validWSID(ws) {
			return ws
		}
	}
	job, _, _ := strings.Cut(key, "/")
	return "ws_" + job
}

// dropArtifacts forgets the files that jobs left in a workspace for the controller to fetch.
func (n *Node) dropArtifacts(wsID string) {
	var gone []string
	n.mu.Lock()
	for k, p := range n.artifacts {
		if n.artifactWorkspace(k, p) == wsID {
			delete(n.artifacts, k)
			gone = append(gone, p)
		}
	}
	n.mu.Unlock()
	n.peerForget(gone)
}

// peerForget makes the peer server forget files that were just taken off n.artifacts: it keeps their hashes by path.
func (n *Node) peerForget(paths []string) {
	n.peer.mu.Lock()
	srv := n.peer.srv
	n.peer.mu.Unlock()
	if srv != nil && len(paths) > 0 {
		srv.Forget(paths...)
	}
}

// resolveArtifact maps "art/<job>/<path>" to a collected file. It is asked for each piece the controller fetches, so its
// workspace counts as in use: a big file over a slow link takes longer than an unused folder is kept (workspaceTTL).
func (n *Node) resolveArtifact(id string) (string, bool) {
	key, ok := strings.CutPrefix(id, "art/")
	if !ok {
		return "", false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := n.artifacts[key]
	if ok {
		ws := n.artifactWorkspace(key, p)
		if _, kept := n.wsLastUsed[ws]; kept {
			n.wsLastUsed[ws] = time.Now()
		}
	}
	return p, ok
}
