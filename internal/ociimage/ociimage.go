// Package ociimage fetches one image from a container registry and unpacks it into a folder, so that a program
// published as an image can run without a container engine (Hermes Agent, cmd/outpost/hermes_install.go).
//
// Everything is addressed by its SHA-256: the tag gives an index, the index names the manifest for this processor, the
// manifest names the settings and the layers, and each is checked against its name before it is used. The one thing
// taken on trust is what the tag points at, over TLS.
package ociimage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxManifest = 4 << 20
	maxLayers   = 256
	maxDownload = 12 << 30
	stall       = 2 * time.Minute // a download that brings nothing for this long is dead
)

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

var retryWait = 2 * time.Second

// Repo is a repository in a registry.
type Repo struct {
	Base   string // https://registry-1.docker.io
	Name   string // nousresearch/hermes-agent
	Client *http.Client

	token string
}

// Blob is one content-addressed file.
type Blob struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// Image is what a tag pointed at for one processor.
type Image struct {
	Digest string   // of the manifest: the identity of these exact files
	Layers []Blob   // in the order they are laid over each other
	Env    []string // the environment the image asks for
	Labels map[string]string
	Built  time.Time
}

// Size is how much there is to download.
func (im *Image) Size() (n int64) {
	for _, l := range im.Layers {
		n += l.Size
	}
	return n
}

const accept = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// get asks the registry for a path below the repository, signing in as nobody when it wants that.
func (r *Repo) get(ctx context.Context, path string, h http.Header) (*http.Response, error) {
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(r.Base, "/")+"/v2/"+r.Name+"/"+path, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range h {
			req.Header[k] = v
		}
		if r.token != "" {
			req.Header.Set("Authorization", "Bearer "+r.token) // not sent on to another host by net/http
		}
		res, err := r.Client.Do(req)
		if err != nil {
			return nil, err
		}
		if res.StatusCode == http.StatusUnauthorized && try == 0 {
			ask := res.Header.Get("WWW-Authenticate")
			res.Body.Close()
			if err := r.signIn(ctx, ask); err != nil {
				return nil, err
			}
			continue
		}
		return res, nil
	}
}

var authPart = regexp.MustCompile(`(\w+)="([^"]*)"`)

// signIn fetches the short-lived token that a registry gives to anyone.
func (r *Repo) signIn(ctx context.Context, ask string) error {
	scheme, rest, _ := strings.Cut(ask, " ")
	p := map[string]string{}
	for _, m := range authPart.FindAllStringSubmatch(rest, -1) {
		p[m[1]] = m[2]
	}
	u, err := url.Parse(p["realm"])
	if !strings.EqualFold(scheme, "bearer") || err != nil || (u.Scheme != "https" && !strings.HasPrefix(r.Base, "http://")) {
		return errors.New("the registry asks for a sign-in of a kind Outpost does not know")
	}
	q := u.Query()
	q.Set("service", p["service"])
	q.Set("scope", "repository:"+r.Name+":pull")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return err
	}
	res, err := r.Client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var t struct {
		Token  string `json:"token"`
		Access string `json:"access_token"`
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("the registry's sign-in answered with an error (HTTP %d)", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxManifest)).Decode(&t); err != nil {
		return err
	}
	if r.token = t.Token; r.token == "" {
		r.token = t.Access
	}
	return nil
}

// doc fetches a small JSON file. ref is a tag or a digest; a digest is checked.
func (r *Repo) doc(ctx context.Context, path, ref string, v any) (string, error) {
	res, err := r.get(ctx, path+ref, http.Header{"Accept": {accept}})
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == 429:
		return "", errors.New("the registry says there were too many downloads from this address: try again in a few hours")
	case res.StatusCode != 200:
		return "", fmt.Errorf("the registry answered with an error (HTTP %d) for %s", res.StatusCode, r.Name)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxManifest+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxManifest {
		return "", errors.New("the registry's answer is too large")
	}
	sum := sha256.Sum256(b)
	got := "sha256:" + hex.EncodeToString(sum[:])
	if digestRe.MatchString(ref) && got != ref {
		return "", errors.New("what the registry sent is not what it announced (checksum)")
	}
	return got, json.Unmarshal(b, v)
}

// Resolve looks up what ref, a tag or a digest, is now for a Linux machine with this processor (GOARCH).
func (r *Repo) Resolve(ctx context.Context, ref, arch string) (*Image, error) {
	var m struct {
		Manifests []struct {
			Blob
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
		Config Blob   `json:"config"`
		Layers []Blob `json:"layers"`
	}
	digest, err := r.doc(ctx, "manifests/", ref, &m)
	if err != nil {
		return nil, err
	}
	if len(m.Manifests) > 0 {
		one := ""
		for _, x := range m.Manifests {
			if x.Platform.OS == "linux" && x.Platform.Architecture == arch {
				one = x.Digest
				break
			}
		}
		if !digestRe.MatchString(one) {
			return nil, fmt.Errorf("there is no version for this machine's processor (%s)", arch)
		}
		m.Manifests = nil
		if digest, err = r.doc(ctx, "manifests/", one, &m); err != nil {
			return nil, err
		}
	}
	im := &Image{Digest: digest, Layers: m.Layers}
	if len(m.Layers) == 0 || len(m.Layers) > maxLayers || !digestRe.MatchString(m.Config.Digest) {
		return nil, errors.New("the registry's description of the image cannot be used")
	}
	for _, l := range m.Layers {
		if !digestRe.MatchString(l.Digest) || l.Size <= 0 || l.Size > maxDownload {
			return nil, errors.New("the registry's description of the image cannot be used")
		}
		if !strings.HasSuffix(l.MediaType, "gzip") {
			return nil, fmt.Errorf("the image is packed in a way Outpost does not know (%s)", l.MediaType)
		}
	}
	if im.Size() > maxDownload {
		return nil, errors.New("the image is too large")
	}
	var cfg struct {
		Created time.Time `json:"created"`
		Config  struct {
			Env    []string          `json:"Env"`
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	if _, err := r.doc(ctx, "blobs/", m.Config.Digest, &cfg); err != nil {
		return nil, err
	}
	im.Env, im.Labels, im.Built = cfg.Config.Env, cfg.Config.Labels, cfg.Created
	return im, nil
}

// Fetch downloads the layers into dir and returns their files in order. What an earlier try left there is used.
// progress is told the bytes that are there so far.
func (r *Repo) Fetch(ctx context.Context, im *Image, dir string, progress func(done int64)) ([]string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var files []string
	var before int64
	for _, l := range im.Layers {
		f := filepath.Join(dir, strings.TrimPrefix(l.Digest, "sha256:"))
		var err error
		for try := range 4 {
			if err = r.fetch(ctx, l, f, func(n int64) { progress(before + n) }); err == nil || ctx.Err() != nil {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(try+1) * retryWait):
			}
		}
		if err != nil {
			return nil, err
		}
		files = append(files, f)
		before += l.Size
		progress(before)
	}
	return files, nil
}

func (r *Repo) fetch(ctx context.Context, l Blob, name string, progress func(int64)) error {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	have, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if have > l.Size {
		return again(f, errors.New("a file from an earlier download is damaged"))
	}
	if have < l.Size {
		ctx, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		dead := time.AfterFunc(stall, func() { stop(errors.New("the download stands still")) })
		defer dead.Stop()
		hd := http.Header{}
		if have > 0 {
			hd.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
		}
		res, err := r.get(ctx, "blobs/"+l.Digest, hd)
		if err != nil {
			return why(ctx, err)
		}
		defer res.Body.Close()
		switch res.StatusCode {
		case http.StatusPartialContent:
		case http.StatusOK: // the whole file, whatever was asked for
			if have > 0 {
				if err := again(f, nil); err != nil {
					return err
				}
				h.Reset()
				have = 0
			}
		default:
			return fmt.Errorf("the registry answered with an error (HTTP %d) in the middle of the download", res.StatusCode)
		}
		buf := make([]byte, 256<<10)
		for {
			n, rerr := res.Body.Read(buf)
			if n > 0 {
				dead.Reset(stall)
				if have += int64(n); have > l.Size {
					return again(f, errors.New("the registry sent more than it announced"))
				}
				h.Write(buf[:n])
				if _, err := f.Write(buf[:n]); err != nil {
					return err
				}
				progress(have)
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return why(ctx, rerr)
			}
		}
		if have < l.Size {
			return errors.New("the download ended early")
		}
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != l.Digest {
		return again(f, errors.New("a downloaded file is damaged (checksum)"))
	}
	return f.Sync()
}

// again empties a file that is no use, so that the next try starts over.
func again(f *os.File, err error) error {
	_, serr := f.Seek(0, io.SeekStart)
	return errors.Join(err, f.Truncate(0), serr)
}

func why(ctx context.Context, err error) error {
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
		return c
	}
	return err
}
