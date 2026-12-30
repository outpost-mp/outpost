package main

// POST /v1/embeddings, the OpenAI embeddings API on top of Embed (embed.go).

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// readyEmbeddingModels lists the library's ready embedding models.
func (c *Controller) readyEmbeddingModels() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, m := range c.models {
		if m.Status == "ready" && m.kind() == kindEmbedding {
			out = append(out, m.Name)
		}
	}
	sort.Strings(out)
	return out
}

// embedInput reads the "input" field: a string or a list of strings.
func embedInput(raw json.RawMessage) ([]string, string) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, "input is required"
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if strings.TrimSpace(one) == "" {
			return nil, "input must not be empty"
		}
		return []string{one}, ""
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		if len(many) == 0 {
			return nil, "input must not be empty"
		}
		for i, s := range many {
			if strings.TrimSpace(s) == "" {
				return nil, "input[" + strconv.Itoa(i) + "] is empty"
			}
		}
		return many, ""
	}
	return nil, "input must be a string or a list of strings: numbers made by another model's tokenizer mean nothing to this one (in LangChain, set check_embedding_ctx_length=False)"
}

// embedErrCode is the HTTP status for an error of Embed.
func embedErrCode(err error) int {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not an embedding model"), strings.Contains(msg, "no embedding model"):
		return 404
	case strings.Contains(msg, "too long"), strings.Contains(msg, "at most"), strings.Contains(msg, "refused the text"):
		return 400
	}
	return 503
}

// cutVectors shortens the vectors to the size the request asked for (0: the model's own). Only models trained for it
// keep their meaning when cut, so others are refused rather than answered with vectors that find the wrong things.
func cutVectors(res *EmbedResult, want int) error {
	if want <= 0 || len(res.Vectors) == 0 || want == len(res.Vectors[0]) {
		return nil
	}
	own, l := len(res.Vectors[0]), strings.ToLower(res.Model)
	if want > own || !(strings.Contains(l, "nomic-embed-text-v1.5") || strings.Contains(l, "qwen3-embedding") || strings.Contains(l, "embeddinggemma")) {
		return fmt.Errorf("dimensions: %s makes vectors of %d numbers, and %d is not possible with it", res.Model, own, want)
	}
	for i, v := range res.Vectors {
		res.Vectors[i] = v[:want]
		normalize(res.Vectors[i])
	}
	return nil
}

func (c *Controller) handleV1Embeddings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model          string          `json:"model"`
		Input          json.RawMessage `json:"input"`
		EncodingFormat string          `json:"encoding_format"`
		Dimensions     int             `json:"dimensions"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		oaiError(w, 400, "invalid_request_error", "bad JSON body")
		return
	}
	if req.EncodingFormat != "" && req.EncodingFormat != "float" && req.EncodingFormat != "base64" {
		oaiError(w, 400, "invalid_request_error", "encoding_format must be float or base64")
		return
	}
	texts, bad := embedInput(req.Input)
	if bad != "" {
		oaiError(w, 400, "invalid_request_error", bad)
		return
	}
	var res *EmbedResult
	var err error
	hold := newAPIHold(w, r)
	w = hold
	hold.during(func() { res, err = c.Embed(r.Context(), req.Model, "", texts) })
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		sayWhen(w, err)
		switch code := embedErrCode(err); code {
		case 404:
			writeJSON(w, code, map[string]any{"error": oaiModelErr(code, err)})
		case 400:
			oaiError(w, code, "invalid_request_error", withoutErrCode(err.Error()))
		default:
			oaiError(w, code, "server_error", withoutErrCode(err.Error()))
		}
		return
	}
	if err := cutVectors(res, req.Dimensions); err != nil {
		oaiError(w, 400, "invalid_request_error", err.Error())
		return
	}
	data := make([]map[string]any, len(res.Vectors))
	for i, v := range res.Vectors {
		var e any = v
		if req.EncodingFormat == "base64" {
			e = base64.StdEncoding.EncodeToString(float32sLE(v))
		}
		data[i] = map[string]any{"object": "embedding", "index": i, "embedding": e}
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data, "model": res.Model,
		"usage": map[string]int{"prompt_tokens": res.Tokens, "total_tokens": res.Tokens}})
}

// float32sLE is the vector as little-endian float32 bytes, as the OpenAI base64 format wants.
func float32sLE(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}
