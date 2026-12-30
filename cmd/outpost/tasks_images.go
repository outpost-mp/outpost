package main

// Image attachments (roadmap row 19). Images are stored in the task folder
// (outside repo/, so they are not part of the zip) and shown to the planner
// only: Claude and OpenRouter as image input, a local planner as image_url
// parts for a vision model (one loaded with its --mmproj file). Nodes get the
// bytes inside the inference request and keep nothing.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
)

const (
	maxTaskImages     = 5
	maxImageBytes     = 5 << 20 // Claude's limit per image
	maxImageBodyBytes = 40 << 20
)

// imageUpload is one attachment as the web UI sends it.
type imageUpload struct {
	Name string `json:"name"`
	Data string `json:"data"`          // base64, or a data: URI
	Web  bool   `json:"web,omitempty"` // a document fetched from a link: outside text (DocInfo.Web)
}

var imageExt = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif"}

// decodeImages validates uploads: size, count and real content type (sniffed,
// not trusted from the name).
func decodeImages(in []imageUpload) ([]llmImage, error) {
	if len(in) > maxTaskImages {
		return nil, fmt.Errorf("at most %d images per message", maxTaskImages)
	}
	out := make([]llmImage, 0, len(in))
	for _, u := range in {
		data := u.Data
		if strings.HasPrefix(data, "data:") {
			if i := strings.Index(data, ","); i >= 0 {
				data = data[i+1:]
			}
		}
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil || len(raw) == 0 {
			return nil, fmt.Errorf("%s: not a readable image", u.Name)
		}
		if len(raw) > maxImageBytes {
			return nil, fmt.Errorf("%s is larger than %d MB", u.Name, maxImageBytes>>20)
		}
		media := sniffImage(raw)
		if _, ok := imageExt[media]; !ok && toPNGName[media] == "" {
			if isHEIC(raw) {
				return nil, fmt.Errorf("%s is a HEIC photo (the iPhone camera format), which is not read; save or share it as JPEG and send that", u.Name)
			}
			return nil, fmt.Errorf("%s: only PNG, JPEG, WebP, GIF, BMP and TIFF images are supported", u.Name)
		}
		if kind := toPNGName[media]; kind != "" {
			// llama-server cannot read WebP ("Failed to load image"), BMP or TIFF, so they are turned into PNG once, here.
			png, err := imageToPNG(media, raw)
			if err != nil {
				return nil, fmt.Errorf("%s: this %s image could not be read (%v); try PNG or JPEG", u.Name, kind, err)
			}
			raw, media = png, "image/png"
		}
		out = append(out, llmImage{Media: media, B64: base64.StdEncoding.EncodeToString(raw)})
	}
	return out, nil
}

func (t *Task) imagesDir() string { return filepath.Join(t.dir, "images") }

// saveImages writes images to the task folder and returns their file names.
func (t *Task) saveImages(imgs []llmImage) ([]string, error) {
	if len(imgs) == 0 {
		return nil, nil
	}
	if t.isDeleted() {
		return nil, errTaskDeleted
	}
	if err := os.MkdirAll(t.imagesDir(), 0o755); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(imgs))
	for _, img := range imgs {
		raw, _ := base64.StdEncoding.DecodeString(img.B64)
		name := newID("img") + imageExt[img.Media]
		if err := writeFileAtomic(filepath.Join(t.imagesDir(), name), raw, 0o600); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, nil
}

// hasRoundImages: the planner of the current round is shown images.
func (t *Task) hasRoundImages() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.ContainsFunc(t.Messages, func(m TaskMessage) bool {
		return m.Round == t.Round && m.Role == "user" && !m.Superseded && len(m.Images) > 0
	})
}

// roundImages loads the images attached in the task's current round.
func (t *Task) roundImages() []llmImage {
	t.mu.Lock()
	var names []string
	for _, m := range t.Messages {
		if m.Round == t.Round && m.Role == "user" && !m.Superseded {
			names = append(names, m.Images...)
		}
	}
	t.mu.Unlock()
	var out []llmImage
	for _, n := range names {
		raw, err := os.ReadFile(filepath.Join(t.imagesDir(), filepath.Base(n)))
		if err != nil {
			continue
		}
		media := http.DetectContentType(raw)
		if _, ok := imageExt[media]; ok {
			if media == "image/webp" { // saved before WebP uploads were turned into PNG
				if png, err := webpToPNG(raw); err == nil {
					raw, media = png, "image/png"
				}
			}
			out = append(out, llmImage{Media: media, B64: base64.StdEncoding.EncodeToString(raw)})
		}
	}
	return out
}

var errNoVisionLocal = errors.New("this planner's model cannot read images. Load a vision model (a catalog model marked Vision, such as Qwen3.6 or Gemma 4) on the node, or plan with Claude or an OpenRouter model that accepts images")

// nodeVision reports whether the model loaded on a node can read images.
func (c *Controller) nodeVision(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	hb := c.peekLiveLocked(id).hb
	if hb == nil || hb.LoadedModel == "" {
		return false
	}
	m := c.models[hb.LoadedModel]
	return m != nil && m.hasVision() && !c.noPicturesLocked(id, hb.LoadedModel)
}

// checkPlannerVision says why a planner cannot take images, or nil if it can.
func (c *Controller) checkPlannerVision(planner, orModel string) error {
	switch {
	case planner == "claude":
		return nil // every Claude model in the price table reads images
	case planner == "openrouter":
		_ = openRouterCatalog().Refresh(context.Background(), c.openRouterKey(), false)
		if m := openRouterCatalog().Get(orModel); m != nil && !m.Vision {
			return fmt.Errorf("%s does not accept images. Pick a vision model in Settings, or plan with Claude", m.Name)
		}
		return nil
	case strings.HasPrefix(planner, "node:"):
		if !c.nodeVision(strings.TrimPrefix(planner, "node:")) {
			return errNoVisionLocal
		}
	}
	return nil
}

// handleTaskImage serves an attached image to the web UI.
func (c *Controller) handleTaskImage(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	raw, err := os.ReadFile(filepath.Join(t.imagesDir(), filepath.Base(r.URL.Query().Get("name"))))
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": gone("image")})
		return
	}
	media := http.DetectContentType(raw)
	if _, ok := imageExt[media]; !ok {
		writeJSON(w, 404, map[string]string{"error": gone("image")})
		return
	}
	w.Header().Set("Content-Type", media)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Write(raw)
}

// readJSONBody decodes a request that may carry images (larger limit).
func readJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImageBodyBytes)).Decode(v)
}

// toPNGName names the picture types that are turned into PNG before a model sees them.
var toPNGName = map[string]string{"image/webp": "WebP", "image/bmp": "BMP", "image/tiff": "TIFF"}

// sniffImage is http.DetectContentType plus TIFF, which it does not know.
func sniffImage(raw []byte) string {
	if bytes.HasPrefix(raw, []byte("II*\x00")) || bytes.HasPrefix(raw, []byte("MM\x00*")) {
		return "image/tiff"
	}
	return http.DetectContentType(raw)
}

// webpToPNG decodes a WebP picture (lossy, lossless or with alpha; animated files are refused by the
// decoder) and encodes it as PNG. The PNG must still fit the per-image limit.
func webpToPNG(raw []byte) ([]byte, error) { return imageToPNG("image/webp", raw) }

// imageToPNG decodes a WebP, BMP or TIFF picture (a multi-page TIFF gives its first page) and encodes it as
// PNG. The size is checked before decoding, so a small file cannot claim a huge picture, and the PNG must
// still fit the per-image limit.
func imageToPNG(media string, raw []byte) ([]byte, error) {
	var cfgOf func(io.Reader) (image.Config, error)
	var dec func(io.Reader) (image.Image, error)
	switch media {
	case "image/webp":
		cfgOf, dec = webp.DecodeConfig, webp.Decode
	case "image/bmp":
		cfgOf, dec = bmp.DecodeConfig, bmp.Decode
	case "image/tiff":
		cfgOf, dec = tiff.DecodeConfig, tiff.Decode
	default:
		return nil, fmt.Errorf("%s is not converted", media)
	}
	cfg, err := cfgOf(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > 16_000_000 {
		return nil, fmt.Errorf("%dx%d pixels is too large", cfg.Width, cfg.Height)
	}
	img, err := dec(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	if buf.Len() > maxImageBytes {
		return nil, fmt.Errorf("it is larger than %d MB as PNG", maxImageBytes>>20)
	}
	return buf.Bytes(), nil
}

// isHEIC reports an HEIF container (HEIC photos, AVIF): an "ftyp" box naming one of their brands. There is no decoder
// for them in pure Go, so they are refused with a message of their own.
func isHEIC(raw []byte) bool {
	if len(raw) < 12 || string(raw[4:8]) != "ftyp" {
		return false
	}
	switch string(raw[8:12]) {
	case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1", "avif", "avis":
		return true
	}
	return false
}
