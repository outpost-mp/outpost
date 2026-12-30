package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Pictures and clips that start from a picture: a photo to change, or the first frame of a clip.
//
// The picture is kept beside the results of its request on the controller and goes when they go. A node gets it inside
// the job, passes it to sd-server in memory and never writes it down.

// featGenInput is what a node says when it knows GenSpec.Input. Every model that takes a picture asks for it, whether a
// request has one or not: a node that ignored the picture would draw something else without a word.
const featGenInput = "node.gen.input"

// How a model uses a picture (ImageModelDef.Input).
const (
	inputOptional = "optional"
	inputRequired = "required"
)

// maxGenInput is the largest picture a request may start from.
const maxGenInput = maxImageBytes

// needsFeature is what a node must know, besides pictures and video, before it is given d. Empty: nothing.
func (d *ImageModelDef) needsFeature() string {
	switch {
	case d.Input != "":
		return featGenInput
	case d.MinBuild > 0:
		return featGenTune
	}
	return ""
}

// nodeKnows says whether a node with these features is new enough for d.
func (d *ImageModelDef) nodeKnows(features []string) bool {
	f := d.needsFeature()
	return f == "" || hasFeature(features, f)
}

// readGenInput checks the picture of a request: PNG or JPEG bytes and their file name. No picture gives nil.
func readGenInput(d *ImageModelDef, data string) (raw []byte, name string, err error) {
	switch {
	case data == "" && d.Input == inputRequired:
		return nil, "", fmt.Errorf("%s works from a picture: add one", d.Label)
	case data == "":
		return nil, "", nil
	case d.Input == "":
		return nil, "", fmt.Errorf("%s cannot start from a picture: choose a model that can", d.Label)
	}
	imgs, err := decodeImages([]imageUpload{{Name: "the picture", Data: data}})
	if err != nil {
		return nil, "", err
	}
	if raw, err = base64.StdEncoding.DecodeString(imgs[0].B64); err != nil {
		return nil, "", err
	}
	if len(raw) > maxGenInput*2 { // a small WebP can be a large PNG
		return nil, "", errors.New("the picture is too large: make it smaller first")
	}
	switch imgs[0].Media {
	case "image/png":
		return raw, "input.png", nil
	case "image/jpeg":
		return raw, "input.jpg", nil
	}
	return nil, "", errors.New("the picture must be a PNG, JPEG, WebP, BMP or TIFF file")
}

// sizeLike is a size with the shape of the picture and about as many pixels as the model is made for.
func sizeLike(d *ImageModelDef, raw []byte) (w, h int) {
	w, h = d.Size, d.DefaultHeight()
	conf, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || conf.Width <= 0 || conf.Height <= 0 {
		return w, h
	}
	most := maxGenSide
	if d.Kind == genVideo {
		most = maxVideoSide
	}
	scale := math.Sqrt(float64(w*h) / (float64(conf.Width) * float64(conf.Height)))
	side := func(n int) int { return min(max(int(math.Round(float64(n)*scale/16))*16, minGenSide), most) }
	return side(conf.Width), side(conf.Height)
}

// genInput reads the picture of a request back for a node. "" when the request has none.
func (c *Controller) genInput(rec *GenRec) (string, error) {
	if rec.Input == "" {
		return "", nil
	}
	b, err := os.ReadFile(filepath.Join(c.genDir(), rec.ID, filepath.Base(rec.Input)))
	if err != nil {
		return "", errors.New("the picture this starts from is gone: add it again in a new request")
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// validInput is a node's own check of the picture in a job.
func validInput(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > base64.StdEncoding.EncodedLen(maxGenInput*2) {
		return errors.New("the picture is too large")
	}
	if _, err := base64.StdEncoding.DecodeString(s); err != nil {
		return errors.New("the picture is damaged")
	}
	return nil
}

// addInput puts the picture into a request to sd-server: the first frame of a clip, or what an edit model looks at.
func addInput(body map[string]any, spec GenSpec) map[string]any {
	switch {
	case spec.Input == "":
	case spec.Kind == genVideo:
		body["init_image"] = spec.Input
	default:
		body["ref_images"] = []string{spec.Input}
	}
	return body
}

// handleGenInput serves the picture a request started from.
func (c *Controller) handleGenInput(w http.ResponseWriter, r *http.Request) {
	rec := c.genOr404(w, r)
	if rec == nil {
		return
	}
	p := filepath.Join(c.genDir(), rec.ID, filepath.Base(rec.Input))
	if _, err := os.Stat(p); rec.Input == "" || err != nil {
		writeJSON(w, 404, map[string]string{"error": gone("picture")})
		return
	}
	w.Header().Set("Content-Type", map[bool]string{true: "image/png", false: "image/jpeg"}[strings.HasSuffix(p, ".png")])
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, p)
}
