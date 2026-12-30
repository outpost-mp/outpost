package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"outpost/internal/llm"
	"path/filepath"
	"strings"
	"testing"
)

func testPNG(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestDecodeImages(t *testing.T) {
	good := testPNG(t)
	imgs, err := decodeImages([]imageUpload{{Name: "a.png", Data: good}, {Name: "b.png", Data: "data:image/png;base64," + good}})
	if err != nil || len(imgs) != 2 || imgs[0].Media != "image/png" {
		t.Fatalf("good images: %+v %v", imgs, err)
	}
	notImage := base64.StdEncoding.EncodeToString([]byte("just some text, not a picture"))
	if _, err := decodeImages([]imageUpload{{Name: "x.png", Data: notImage}}); err == nil || !strings.Contains(err.Error(), "only PNG") {
		t.Errorf("text posing as an image: %v", err)
	}
	if _, err := decodeImages([]imageUpload{{Name: "x.png", Data: "%%%"}}); err == nil {
		t.Error("bad base64 accepted")
	}
	many := make([]imageUpload, maxTaskImages+1)
	if _, err := decodeImages(many); err == nil {
		t.Error("too many images accepted")
	}
	big := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, maxImageBytes)...)
	if _, err := decodeImages([]imageUpload{{Name: "big.png", Data: base64.StdEncoding.EncodeToString(big)}}); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("oversized image: %v", err)
	}
}

func TestSaveAndReloadRoundImages(t *testing.T) {
	task := &Task{ID: "t1", dir: t.TempDir(), Round: 2}
	imgs, _ := decodeImages([]imageUpload{{Name: "a.png", Data: testPNG(t)}})
	names, err := task.saveImages(imgs)
	if err != nil || len(names) != 1 || !strings.HasSuffix(names[0], ".png") {
		t.Fatalf("save: %v %v", names, err)
	}
	if _, err := os.Stat(filepath.Join(task.dir, "images", names[0])); err != nil {
		t.Fatal(err)
	}
	task.Messages = []TaskMessage{{Role: "user", Round: 1, Images: []string{"old.png"}}, {Role: "user", Round: 2, Images: names}}
	got := task.roundImages()
	if len(got) != 1 || got[0].B64 != imgs[0].B64 {
		t.Fatalf("round images: %+v", got)
	}
}

func TestClaudeSendsImageBlocks(t *testing.T) {
	var body struct {
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":2}}`))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	img := llmImage{Media: "image/png", B64: testPNG(t)}
	if _, err := callClaude(context.Background(), "k", "claude-sonnet-5-5", llmRequest{System: "s", User: "look", MaxTokens: 100, Images: []llmImage{img}}); err != nil {
		t.Fatal(err)
	}
	c := body.Messages[0].Content
	if len(c) != 2 || c[0]["type"] != "image" || c[1]["type"] != "text" || c[1]["text"] != "look" {
		t.Fatalf("content blocks: %+v", c)
	}
	src := c[0]["source"].(map[string]any)
	if src["type"] != "base64" || src["media_type"] != "image/png" || src["data"] != img.B64 {
		t.Errorf("image source: %+v", src)
	}
}

func TestOpenRouterImagesAndVisionFlag(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"v/eyes","name":"Eyes","architecture":{"input_modalities":["text","image"]},"pricing":{"prompt":"0","completion":"0"}},{"id":"v/blind","name":"Blind","architecture":{"input_modalities":["text"]},"pricing":{"prompt":"0","completion":"0"}}]}`))
		default:
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		}
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_OPENROUTER_URL", srv.URL)
	cat := &orCatalog{}
	if err := cat.Refresh(context.Background(), "k", true); err != nil {
		t.Fatal(err)
	}
	oldCat := llm.OpenRouterModels
	t.Cleanup(func() { llm.OpenRouterModels = oldCat })
	llm.OpenRouterModels = cat
	if !cat.Get("v/eyes").Vision || cat.Get("v/blind").Vision {
		t.Fatal("vision flag not parsed from input_modalities")
	}
	c := &Controller{}
	if err := c.checkPlannerVision("openrouter", "v/eyes"); err != nil {
		t.Errorf("vision model refused: %v", err)
	}
	if err := c.checkPlannerVision("openrouter", "v/blind"); err == nil || !strings.Contains(err.Error(), "does not accept images") {
		t.Errorf("text-only model: %v", err)
	}
	img := llmImage{Media: "image/jpeg", B64: "QUJD"}
	if _, err := callOpenRouter(context.Background(), "k", "v/eyes", llmRequest{System: "s", User: "look", MaxTokens: 10, Images: []llmImage{img}}); err != nil {
		t.Fatal(err)
	}
	parts := got["messages"].([]any)[1].(map[string]any)["content"].([]any)
	url := parts[1].(map[string]any)["image_url"].(map[string]any)["url"]
	if len(parts) != 2 || url != "data:image/jpeg;base64,QUJD" {
		t.Errorf("parts: %+v", parts)
	}
}

func TestLocalPlannerNeedsVisionModel(t *testing.T) {
	c := &Controller{
		lives: hbLives(map[string]*Heartbeat{"text": {LoadedModel: "coder"}, "eyes": {LoadedModel: "qwen3.6"}, "none": {}}),
		models: map[string]*ModelRec{
			"coder":   {HFFiles: []string{"coder-Q4_K_M.gguf"}},
			"qwen3.6": {HFFiles: []string{"Qwen3.6-Q4_K_M.gguf", "mmproj-F16.gguf"}},
		},
	}
	if err := c.checkPlannerVision("node:text", ""); err != errNoVisionLocal {
		t.Errorf("text model: %v", err)
	}
	if err := c.checkPlannerVision("node:none", ""); err != errNoVisionLocal {
		t.Errorf("no model: %v", err)
	}
	if err := c.checkPlannerVision("node:eyes", ""); err != nil {
		t.Errorf("vision model: %v", err)
	}
	if err := c.checkPlannerVision("claude", ""); err != nil {
		t.Errorf("claude: %v", err)
	}
	// nodeCall must not send images to a node that cannot read them.
	_, err := c.nodeCall(context.Background(), &Task{}, "text", llmRequest{Images: []llmImage{{Media: "image/png", B64: "QQ=="}}}, false)
	if err != errNoVisionLocal {
		t.Errorf("nodeCall: %v", err)
	}
}

func TestChatPayload(t *testing.T) {
	out, _ := json.Marshal(chatPayload([]ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "u", Images: []string{"data:image/png;base64,QQ=="}}}))
	want := `[{"content":"s","role":"system"},{"content":[{"text":"u","type":"text"},{"image_url":{"url":"data:image/png;base64,QQ=="},"type":"image_url"}],"role":"user"}]`
	if string(out) != want {
		t.Errorf("payload:\n%s\nwant\n%s", out, want)
	}
	// A program's own tool may answer with a picture: the answer still says which call it is for.
	out, _ = json.Marshal(chatPayload([]ChatMessage{{Role: "tool", ToolCallID: "c1", Content: "shot", Images: []string{"data:,"}}}))
	want = `[{"content":[{"text":"shot","type":"text"},{"image_url":{"url":"data:,"},"type":"image_url"}],"role":"tool","tool_call_id":"c1"}]`
	if string(out) != want {
		t.Errorf("payload:\n%s\nwant\n%s", out, want)
	}
}

func TestCatalogVisionModels(t *testing.T) {
	n := 0
	for _, ce := range modelCatalog {
		if ce.MMProj == "" {
			continue
		}
		if !isMMProj(ce.MMProj) {
			t.Errorf("%s: %q is not an mmproj name", ce.ID, ce.MMProj)
		}
		for _, f := range ce.Files {
			if isMMProj(f) {
				t.Errorf("%s: mmproj listed among model files", ce.ID)
			}
		}
		if !ce.Speech { // a speech model's projector is an audio one (speech.go)
			n++
		}
	}
	if n != 28 {
		t.Errorf("want 28 catalog models wired for vision (Qwen3.5, Qwen3.6, Qwen3.8, Qwen4, Gemma 4, Nemotron 3.5 Super VL, NemoChonk, Inkling 2 Mini, GLM 5.3 Flash, Muse Glimmer 1.5), got %d", n)
	}
	m := &ModelRec{HFFiles: []string{"a.gguf", "mmproj-F16.gguf"}}
	if !m.hasVision() || (&ModelRec{HFFiles: []string{"a.gguf"}}).hasVision() {
		t.Error("hasVision")
	}
}

// llama-server cannot read WebP, so an uploaded WebP picture is turned into PNG (live lab run, 2026-12-12).
func TestDecodeImagesWebPBecomesPNG(t *testing.T) {
	const badger = "UklGRk4FAABXRUJQVlA4IEIFAABwKQCdASpAAWQAPtFirE6oJaSiJjL7MQAaCWlu4XHhG/Np8o/3b8WvCLHh1lvsx+5/KDkLlJ2VO9P/nvRTSoaAH8o/xv6pex5oG+tuAx+0Zd19N9mLeSYp61xwfgKYeFyqfH7e08qEGgECFI0v/SFBlISr1mgRyDXZ+VmUL5/Z5TwGZi6UIbOa0pyBRDPCf9lEY4r9BCT5+Um7QUY/bzqgM0AMdgo/YHUpINuWIifLcsnMFHcqVbppB/2WVP645WjmlzPMa+LhtFnrOcYkU0yVd7y4X329bl0nxnJKih1Bry2BihCHyKgrrbu+MQVN2NUe3xEc+AE1hlA2euxZ9OZjzZKLXeKkp7RzA56hxjXr6fKYEJSAWondnyLpN/EDfNoBqIOuDnoRouNskOMMHi3O4v/Zmojft/LOo/N0LX04AoiZzVUa+m+zFvJMU9a44TDBsWUAAP7+SDziTUzb+pi3KN+tD9da9YYuMINp4MpR6P2/nYCV6yo/ESQJaWavXNMgH9vbErKSkUJvhxbRIAiTnEHz7aeozBZmQsUD9KAcJKbmKVfbNtqBPY+Qx+1WNUd579OcFR67hLbEgDTwovldUYpdgSwyOfxKLLjg5EyNdLDB5+3V5JSn/MrXqczFZurzy0CfsJPUwVmqIV9qWe3s12dNL4XX6+hgSyq8bnyBOIlUs8ks31Ci0fB9ofvCTZlvjkLte0P7wSXlciya6s/qK+qByO7ZS5Mqz79YZODW7OfDp5Z84Wkm81ziea+LM+aNqgOeGR4lJIrcKsmyJICVshrRQBZejE0b5iZU/qsf2sL6YJsq35cHZztPyboV/n1+/GYf2Dh97XwEyPGhMgcQzJHA4JpCgMzQ8w0yLJdlKU7riLc9iY3kABijnpEXi+GlIyFfm3kFYbjgBKVMUTd4BAkVzWfLcGgZfmCzxPAIVFZLbp7/BRT++LNxiygqFG4fwa2j9uqIM4GiZoXtH8nH4ZFUK5j7LZkj6Im7V5JT7kmlER7yuPx3V3/x5J2fv95OxbdAh346FxBrplHTd0K/z6wPXxd+3xfgyhSpqa15hK9FVyOLNNSa4Pm1+a81oU1MS+ASJlWfW2+AO4MRlftDaaLlOOa/duwmwSYSc/3Z02f8nEYJutKS04j3nRY9P8/Om994z0186qx/1rEegucpmfZcX6sxJkswqzW+1/WL0ZHdEP6pqA/RnvaCiWyJgRP6ZlKcp6s3bOjrgXmd31808luRg2kfM9wdcamuOJse4uOQS8/IQGl4dEzDPkLKAIhiR4h4j5qBU0kpqtW7KhP5cGsSYi+DVsOybrflNq4CajHxUoRkVc74WBJp9dod0huxgfcAio/Y2l0ZZ9cgEFL4Zs6hKlnvG+kRL3OaB2xJc3MoPntxsbF3vjayaxKDCmSB8+8cEGX5ph5xtb/3A/+d/L/upZCrZhSgXJc9T4pyG1QsSNuTSKaeIn84fabrQ/xhKxXVmiNESKz8K2gGlGg0titTRID6Fm3PyJ/s87vG04tJCa1R4MkTaTNHBLdI+mFiLuKjwOceE0/MOxLf1d8Q5RQRsV6z389vGWKI1QL0hitddmGDP9Apv2AdRk0oylQU7aKvVzyzJJj/vj4IInLHJgHdk1r6S5YB0H8laEYddu1LHVm9Swqk2C14ScvTAiMidZws2ApF3P2SzXIJ1cUt8sU02po50lXf35h9BOkEwbX4i+XAoLi91ZZYnGIMw3t46rMmSxX40T3M9cLYsIRstYI9kFYgdLIZ8PZ496fqrgyo4TDHYt6xuvCuLQbgAAAAAA=="
	imgs, err := decodeImages([]imageUpload{{Name: "badger.webp", Data: badger}})
	if err != nil || len(imgs) != 1 || imgs[0].Media != "image/png" {
		t.Fatalf("%v %+v", err, imgs)
	}
	raw, _ := base64.StdEncoding.DecodeString(imgs[0].B64)
	if http.DetectContentType(raw) != "image/png" {
		t.Fatal("not a PNG")
	}
	// A broken WebP file says so instead of reaching the model.
	if _, err := decodeImages([]imageUpload{{Name: "bad.webp", Data: base64.StdEncoding.EncodeToString([]byte("RIFF\x10\x00\x00\x00WEBPVP8 junkjunk"))}}); err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Fatal(err)
	}
}

// BMP and TIFF pictures (scans, old screenshots) are turned into PNG too; a TIFF that claims a huge size is refused
// before it is decoded.
func TestDecodeImagesBMPAndTIFFBecomePNG(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := range src.Pix {
		src.Pix[i] = byte(i)
	}
	var bb, tb bytes.Buffer
	if err := bmp.Encode(&bb, src); err != nil {
		t.Fatal(err)
	}
	if err := tiff.Encode(&tb, src, &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"scan.bmp": bb.Bytes(), "scan.tif": tb.Bytes()} {
		imgs, err := decodeImages([]imageUpload{{Name: name, Data: base64.StdEncoding.EncodeToString(data)}})
		if err != nil || len(imgs) != 1 || imgs[0].Media != "image/png" {
			t.Fatalf("%s: %v %+v", name, err, imgs)
		}
		raw, _ := base64.StdEncoding.DecodeString(imgs[0].B64)
		got, err := png.Decode(bytes.NewReader(raw))
		if err != nil || got.Bounds().Dx() != 40 || got.Bounds().Dy() != 30 {
			t.Fatalf("%s: %v %v", name, err, got.Bounds())
		}
	}
	// A TIFF header that claims 100000 x 100000 pixels.
	huge := tb.Bytes()
	for _, bad := range [][]byte{append([]byte("II*\x00"), make([]byte, 40)...), patchTIFFSize(huge)} {
		if _, err := decodeImages([]imageUpload{{Name: "bad.tif", Data: base64.StdEncoding.EncodeToString(bad)}}); err == nil || !strings.Contains(err.Error(), "could not be read") {
			t.Fatalf("bad TIFF: %v", err)
		}
	}
}

// patchTIFFSize rewrites the ImageWidth and ImageLength tags of a little-endian TIFF to 100000.
func patchTIFFSize(in []byte) []byte {
	b := append([]byte(nil), in...)
	le := binary.LittleEndian
	ifd := int(le.Uint32(b[4:]))
	n := int(le.Uint16(b[ifd:]))
	for i := 0; i < n; i++ {
		e := ifd + 2 + 12*i
		if tag := le.Uint16(b[e:]); tag == 256 || tag == 257 {
			le.PutUint16(b[e+2:], 4) // LONG
			le.PutUint32(b[e+8:], 100000)
		}
	}
	return b
}

// The lab's live.read-bmp-tiff pictures convert.
func TestBadgerFixturesConvert(t *testing.T) {
	for _, name := range []string{"badger.bmp.gz", "badger.tif.gz"} {
		raw := gunzipTestdata(t, "testdata/"+name)
		if _, err := decodeImages([]imageUpload{{Name: name, Data: base64.StdEncoding.EncodeToString(raw)}}); err != nil {
			t.Fatal(name, err)
		}
	}
}
