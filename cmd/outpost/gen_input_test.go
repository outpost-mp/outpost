package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testPicture(t *testing.T, w, h int, jpg bool) []byte {
	var b bytes.Buffer
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	err := png.Encode(&b, m)
	if jpg {
		b.Reset()
		err = jpeg.Encode(&b, m, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPictureToStartFromIsChecked(t *testing.T) {
	must, can, no := &ImageModelDef{Label: "Edit", Input: inputRequired}, &ImageModelDef{Input: inputOptional}, &ImageModelDef{Label: "Plain"}
	b64 := base64.StdEncoding.EncodeToString
	pic := testPicture(t, 20, 10, false)
	for _, x := range []struct {
		d               *ImageModelDef
		data, name, bad string
	}{
		{must, "", "", "works from a picture"},
		{can, "", "", ""},
		{no, "", "", ""},
		{no, b64(pic), "", "cannot start from a picture"},
		{must, b64(pic), "input.png", ""},
		{can, "data:image/jpeg;base64," + b64(testPicture(t, 20, 10, true)), "input.jpg", ""},
		{must, b64([]byte("GIF89a..........................")), "", "must be a PNG"},
		{must, b64([]byte("#!/bin/sh")), "", "only PNG"},
		{must, "%%%", "", "not a readable image"},
	} {
		raw, name, err := readGenInput(x.d, x.data)
		if name != x.name || (err != nil) != (x.bad != "") || err != nil && !strings.Contains(err.Error(), x.bad) || (raw != nil) != (x.name != "") {
			t.Errorf("%.20q: %q, %v", x.data, name, err)
		}
	}
}

func TestSizeLikeThePicture(t *testing.T) {
	pic, clip := &ImageModelDef{Size: 1024}, &ImageModelDef{Kind: genVideo, Size: 832, Height: 480}
	for _, x := range []struct {
		d            *ImageModelDef
		w, h, ow, oh int
	}{{pic, 400, 400, 1024, 1024}, {pic, 400, 300, 1184, 880}, {pic, 1000, 10, 2048, 256}, {clip, 300, 400, 544, 736}, {clip, 2000, 100, 1280, 256}} {
		if w, h := sizeLike(x.d, testPicture(t, x.w, x.h, false)); w != x.ow || h != x.oh {
			t.Errorf("%dx%d: %dx%d", x.w, x.h, w, h)
		}
	}
	if w, h := sizeLike(clip, []byte("x")); w != 832 || h != 480 {
		t.Errorf("a picture that is not read: %dx%d", w, h)
	}
}

func TestSDRequestCarriesThePicture(t *testing.T) {
	if b := sdRequestBody(GenSpec{Prompt: "p", Input: "QUJD"}); !reflect.DeepEqual(b["ref_images"], []string{"QUJD"}) || b["init_image"] != nil {
		t.Errorf("a picture: %v", b)
	}
	if b := sdRequestBody(GenSpec{Kind: genVideo, Prompt: "p", Input: "QUJD"}); b["init_image"] != "QUJD" || b["ref_images"] != nil {
		t.Errorf("a clip: %v", b)
	}
	if b := sdRequestBody(GenSpec{Prompt: "p"}); b["init_image"] != nil || b["ref_images"] != nil {
		t.Errorf("without: %v", b)
	}
	if validInput("not base64!") == nil || validInput(strings.Repeat("A", 20<<20)) == nil || validInput("QUJD") != nil {
		t.Error("the node's check")
	}
}

// From the request to the job: the picture is kept beside the results, sent to the node, shown to its owner and deleted
// with the request. Nodes that do not know pictures are left out.
func TestPictureGoesWithTheRequest(t *testing.T) {
	c := genController(t)
	d := imageModel("flux1-kontext-q4")
	c.gens.settings.Accepted = map[string]time.Time{d.ID: time.Now()}
	h := c.nodes["n"].Hello
	h.Features = []string{"node.gen", "node.video", featGenTune}
	pic := testPicture(t, 40, 30, false)
	ask := func() (*GenRec, error) {
		return c.newGen(GenRequest{Model: d.ID, Prompt: "make it night", Image: base64.StdEncoding.EncodeToString(pic)}, "web")
	}
	if _, err := ask(); err == nil || !strings.Contains(err.Error(), "has to be updated there first") {
		t.Fatalf("an old node: %v", err)
	}
	h.Features = append(h.Features, featGenInput)
	rec, err := ask()
	if err != nil {
		t.Fatal(err)
	}
	if rec.Input != "input.png" || rec.Width != 1184 || rec.Height != 880 {
		t.Fatalf("%+v", rec)
	}
	got, err := c.genInput(rec)
	if err != nil || got != base64.StdEncoding.EncodeToString(pic) {
		t.Fatalf("read back: %v", err)
	}
	if b, _ := json.Marshal(rec); strings.Contains(string(b), got[:40]) {
		t.Error("the record holds the picture itself")
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.SetPathValue("id", rec.ID)
	w := httptest.NewRecorder()
	if c.handleGenInput(w, req); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), pic) || w.Header().Get("Content-Type") != "image/png" {
		t.Errorf("%d %s", w.Code, w.Header())
	}
	c.deleteGen(rec.ID)
	if _, err := os.Stat(filepath.Join(c.genDir(), rec.ID)); err == nil {
		t.Error("the picture outlived its request")
	}
	if _, err := c.genInput(rec); err == nil {
		t.Error("a picture that is gone was not noticed")
	}
	if id, _ := c.readyImageModel(); id != "" && imageModel(id).Input == inputRequired {
		t.Errorf("the chat would make a picture with %s", id)
	}
}
