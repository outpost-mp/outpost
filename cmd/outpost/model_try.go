package main

// Try one of the small helper models by name (speech, reranker, decision, embedding). Outpost picks these models
// itself (the catalog's first), so a newly added one could not be asked anything while a listed one is in the
// library. An admin names the model and the node here and gets its bare answer; nothing is stored, and no pause
// after a failure is set, so a bad model tried this way never takes the working one out of use.
// testing/model_check.py uses it.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const modelTryWait = 40 * time.Minute // the copy to the node included

type modelTryReq struct {
	Node string `json:"node"` // node ID
	// Speech: a WAV clip like POST /api/speech/transcribe takes, in base64.
	Audio string `json:"audio"`
	// Reranker and embedding: which of the docs answers the query. Answers one score per doc, higher is better.
	Query string   `json:"query"`
	Docs  []string `json:"docs"`
	// Decision: one multiple-choice question.
	State        string         `json:"state"`
	Instructions string         `json:"instructions"`
	Options      []DecideOption `json:"options"`
}

// tryJob turns the request into the job for this kind of model, and names the node feature the job needs.
func tryJob(m *ModelRec, kind string, req *modelTryReq) (job *JobDispatch, feature string, err error) {
	var spec any
	job = &JobDispatch{}
	switch kind {
	case kindSpeech:
		wav, err := base64.StdEncoding.DecodeString(req.Audio)
		if err != nil || len(wav) == 0 {
			return nil, "", errors.New("give audio: a 16 kHz mono WAV clip in base64")
		}
		if _, err := parseWAV(wav); err != nil {
			return nil, "", err
		}
		job.Kind, job.TimeoutS, spec = "transcribe", int(speechJobTimeout.Seconds()), TranscribeSpec{Model: m.Name, Audio: req.Audio}
	case kindRerank, kindEmbedding:
		if req.Query == "" || len(req.Docs) == 0 || len(req.Docs) > rerankMaxDocs {
			return nil, "", fmt.Errorf("give a query and 1 to %d docs", rerankMaxDocs)
		}
		query, docs := clipRunes(req.Query, rerankQueryChars), make([]string, len(req.Docs))
		for i, d := range req.Docs {
			docs[i] = clipRunes(d, rerankDocChars)
		}
		if kind == kindRerank {
			job.Kind, job.TimeoutS, spec = "rerank", int(rerankJobTimeout.Seconds()), RerankSpec{Model: m.Name, Query: query, Docs: docs}
			break
		}
		texts := []string{embedPrefix(m.Name, "query") + query}
		for _, d := range docs {
			texts = append(texts, embedPrefix(m.Name, "document")+d)
		}
		job.Kind, job.TimeoutS, spec = "embed", int(embedJobTimeout.Seconds()), EmbedSpec{Model: m.Name, Texts: texts}
	case kindDecision:
		s := DecideSpec{Model: m.Name, State: req.State, Instructions: req.Instructions, Options: req.Options}
		if bad := checkDecideSpec(s); bad != "" {
			return nil, "", errors.New(bad)
		}
		job.Kind, job.TimeoutS, spec = "decide", int(decideJobTimeout.Seconds()), s
	default:
		return nil, "", errors.New("this is not a speech, reranker, decision or embedding model: load it and ask it in a chat")
	}
	job.Spec, _ = json.Marshal(spec)
	if job.Kind != "embed" { // every node new enough for embed jobs takes them without naming a feature
		feature = "job." + job.Kind
	}
	return job, feature, nil
}

// handleTryModel: POST /api/models/{name}/try. Answers {"text"}, {"scores"} or the decision's own answer, with "node".
func (c *Controller) handleTryModel(w http.ResponseWriter, r *http.Request) {
	var req modelTryReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, speechBodyMax)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	c.mu.Lock()
	m, n := c.models[r.PathValue("name")], c.nodes[req.Node]
	ready, kind := m != nil && m.Status == "ready", ""
	if m != nil {
		kind = m.kind()
	}
	online := n != nil && c.peekLiveLocked(req.Node).conn != nil && n.Hello != nil
	busy := c.setupHoldsLocked(req.Node)
	hb := c.peekLiveLocked(req.Node).hb
	paused := hb != nil && hb.Paused
	var hello Hello
	if online {
		hello = *n.Hello
	}
	c.mu.Unlock()
	if m != nil {
		var names []string
		for _, f := range m.Files {
			names = append(names, f.Path)
		}
		if collide, msg := hasCaseCollision(names); collide {
			writeJSON(w, 400, map[string]string{"error": msg})
			return
		}
	}
	switch {
	case m == nil:
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	case !ready:
		writeJSON(w, 409, map[string]string{"error": "that model is not ready in the library yet: check its download on the Models page"})
		return
	case !online:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	case paused:
		writeJSON(w, 409, map[string]string{"error": "this node is paused: resume it first"})
		return
	case busy:
		writeJSON(w, 409, map[string]string{"error": "this node is already setting up a model: wait until it has finished, then try again"})
		return
	}
	job, feature, err := tryJob(m, kind, &req)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if hello.Runtime == nil || feature != "" && !hasFeature(hello.Features, feature) || feature == "" && nodeBefore(&hello, sinceEmbed) {
		writeJSON(w, 409, map[string]string{"error": "this node cannot run that kind of model: it needs llama.cpp and a newer Outpost"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), modelTryWait)
	defer cancel()
	out, err := c.runTry(ctx, req.Node, m, job)
	if err != nil {
		if r.Context().Err() != nil {
			return // the caller went away
		}
		writeJSON(w, 502, map[string]string{"error": explainErr(err)})
		return
	}
	out["model"], out["node"] = m.Name, req.Node
	writeJSON(w, 200, out)
}

// runTry copies the model to the node if it is not there and runs the one job.
func (c *Controller) runTry(ctx context.Context, id string, m *ModelRec, job *JobDispatch) (map[string]any, error) {
	if err := c.ensureModelOnNode(ctx, id, m); err != nil {
		return nil, err
	}
	ch, err := c.dispatchJob(id, job, "try "+m.Name)
	if err != nil {
		return nil, err
	}
	var res *JobResult
	select {
	case res = <-ch:
	case <-ctx.Done():
		c.cancelJob(job.JobID)
		return nil, ctx.Err()
	}
	if res.Status != "succeeded" {
		if res.Error != nil {
			return nil, res.Error
		}
		return nil, errors.New("the try " + res.Status)
	}
	c.useStore().note(id, m.Name, time.Now())
	switch job.Kind {
	case "transcribe":
		var o TranscribeOutput
		if err := json.Unmarshal(res.Output, &o); err != nil {
			return nil, err
		}
		return map[string]any{"text": o.Text}, nil
	case "rerank":
		var o RerankOutput
		if err := json.Unmarshal(res.Output, &o); err != nil {
			return nil, err
		}
		return map[string]any{"scores": o.Scores}, nil
	case "decide":
		var o DecideOutput
		if err := json.Unmarshal(res.Output, &o); err != nil {
			return nil, err
		}
		return map[string]any{"choice": o.Choice, "confidence": o.Confidence, "probabilities": o.Probabilities}, nil
	}
	var o EmbedOutput
	if err := json.Unmarshal(res.Output, &o); err != nil {
		return nil, err
	}
	if len(o.Vectors) < 2 {
		return nil, errors.New("the model returned no vectors")
	}
	if err := checkEmbedShape(o.Vectors, len(o.Vectors)); err != nil {
		return nil, err
	}
	for _, v := range o.Vectors {
		normalize(v)
	}
	scores := make([]float64, len(o.Vectors)-1)
	for i, v := range o.Vectors[1:] {
		for j := range v {
			scores[i] += float64(v[j]) * float64(o.Vectors[0][j])
		}
	}
	return map[string]any{"scores": scores, "dim": len(o.Vectors[0])}, nil
}
