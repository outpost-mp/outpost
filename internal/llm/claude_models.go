package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Which Claude models there are, and what they cost. The list comes from Anthropic's models API when there is a key
// (ListClaudeModels), so a new model shows up without a new Outpost. That API has no prices, so those come from the
// table below; a model that is not in it is counted at the highest known price of its line (PriceOf), so that a
// spending cap stops a task too early and never too late.

// Price is USD per million tokens. Source: platform.claude.com pricing,
// checked 2026-12-24. Haiku 5.5 costs more above 100k input tokens.
type Price struct {
	Label                       string
	In, Out, CacheWrite, CacheR float64
	LongIn, LongOut             float64 // for prompts over 100k tokens (Haiku only); 0 = same
	Guess                       bool    // not in the table: the highest price of the model's line
}

var ClaudePrices = map[string]Price{
	"claude-sonnet-5-6": {Label: "Claude Sonnet 5.6", In: 2, Out: 10, CacheWrite: 2.5, CacheR: 0.10},
	"claude-sonnet-5-5": {Label: "Claude Sonnet 5.5", In: 2, Out: 10, CacheWrite: 2.5, CacheR: 0.10},
	"claude-sonnet-5":   {Label: "Claude Sonnet 5", In: 2, Out: 10, CacheWrite: 2.5, CacheR: 0.20},
	"claude-sonnet-4-6": {Label: "Claude Sonnet 4.6", In: 3, Out: 15, CacheWrite: 3.75, CacheR: 0.30},
	"claude-opus-5-6":   {Label: "Claude Opus 5.6", In: 4, Out: 20, CacheWrite: 5, CacheR: 0.20},
	"claude-opus-5-5":   {Label: "Claude Opus 5.5", In: 4, Out: 20, CacheWrite: 5, CacheR: 0.20},
	"claude-opus-5":     {Label: "Claude Opus 5", In: 5, Out: 25, CacheWrite: 6.25, CacheR: 0.50},
	"claude-opus-4-8":   {Label: "Claude Opus 4.8", In: 5, Out: 25, CacheWrite: 6.25, CacheR: 0.50},
	"claude-opus-4-7":   {Label: "Claude Opus 4.7", In: 5, Out: 25, CacheWrite: 6.25, CacheR: 0.50},
	"claude-opus-4-6":   {Label: "Claude Opus 4.6", In: 5, Out: 25, CacheWrite: 6.25, CacheR: 0.50},
	"claude-opus-4-5":   {Label: "Claude Opus 4.5", In: 5, Out: 25, CacheWrite: 6.25, CacheR: 0.50},
	"claude-haiku-5-5":  {Label: "Claude Haiku 5.5", In: 0.10, Out: 0.50, CacheWrite: 0.125, CacheR: 0.01, LongIn: 0.50, LongOut: 2.50},
	"claude-haiku-4-5":  {Label: "Claude Haiku 4.5", In: 1, Out: 5, CacheWrite: 1.25, CacheR: 0.10},
	"claude-fable-5-2":  {Label: "Claude Fable 5.2", In: 8, Out: 40, CacheWrite: 10, CacheR: 0.20},
	"claude-fable-5-1":  {Label: "Claude Fable 5.1", In: 10, Out: 50, CacheWrite: 12.5, CacheR: 0.25},
	"claude-fable-5":    {Label: "Claude Fable 5", In: 10, Out: 50, CacheWrite: 12.5, CacheR: 1},
	"claude-mythos-5-2": {Label: "Claude Mythos 5.2", In: 8, Out: 40, CacheWrite: 10, CacheR: 0.20},
	"claude-mythos-5-1": {Label: "Claude Mythos 5.1", In: 10, Out: 50, CacheWrite: 12.5, CacheR: 0.25},
	"claude-mythos-5":   {Label: "Claude Mythos 5", In: 10, Out: 50, CacheWrite: 12.5, CacheR: 1},
}

// ClaudeModel is one model a key can use, as the models API describes it.
type ClaudeModel struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Line    string `json:"line,omitempty"`    // sonnet, opus, haiku, fable, ...
	Retires string `json:"retires,omitempty"` // YYYY-MM-DD, or "soon": the model is on its way out
}

// BuiltinClaudeModels is what is offered until the list has been read with a key, newest first.
var BuiltinClaudeModels = []ClaudeModel{
	{ID: "claude-sonnet-5-6", Label: "Claude Sonnet 5.6", Line: "sonnet"},
	{ID: "claude-opus-5-6", Label: "Claude Opus 5.6", Line: "opus"},
	{ID: "claude-haiku-5-5", Label: "Claude Haiku 5.5", Line: "haiku"},
	{ID: "claude-fable-5-2", Label: "Claude Fable 5.2", Line: "fable"},
	{ID: "claude-sonnet-5-5", Label: "Claude Sonnet 5.5", Line: "sonnet"},
	{ID: "claude-opus-5-5", Label: "Claude Opus 5.5", Line: "opus"},
}

var (
	claudeIDRe   = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.-]{0,80}$`)
	claudeDateRe = regexp.MustCompile(`-\d{8}$`)
	claudeNameRe = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?$`)
)

// claudeBase is the model's id without the release date some older models carry.
func claudeBase(id string) string { return claudeDateRe.ReplaceAllString(id, "") }

func claudeLine(id string) string {
	if m := claudeNameRe.FindStringSubmatch(claudeBase(id)); m != nil {
		return m[1]
	}
	return ""
}

// ClaudeLabel is a model's name for people: "Claude Opus 5.6". An id it cannot read is returned as it is.
func ClaudeLabel(id string) string {
	base := claudeBase(id)
	if p, ok := ClaudePrices[base]; ok {
		return p.Label
	}
	m := claudeNameRe.FindStringSubmatch(base)
	if m == nil {
		return id
	}
	v := m[2]
	if m[3] != "" {
		v += "." + m[3]
	}
	return "Claude " + strings.ToUpper(m[1][:1]) + m[1][1:] + " " + v
}

// PriceOf is what a model costs. A Claude model that is not in the table (newer than this Outpost) gets the highest
// price of its line, or of every line when the line is new too, marked Guess.
func PriceOf(id string) Price {
	if p, ok := ClaudePrices[claudeBase(id)]; ok {
		return p
	}
	if !claudeIDRe.MatchString(id) {
		return Price{}
	}
	top := func(line string) (g Price, found bool) {
		for k, p := range ClaudePrices {
			if line != "" && claudeLine(k) != line {
				continue
			}
			found = true
			g.In, g.Out = max(g.In, p.In, p.LongIn), max(g.Out, p.Out, p.LongOut)
			long := 1.0
			if p.LongIn > 0 {
				long = p.LongIn / p.In // the cache prices follow the input price (UsageCost)
			}
			g.CacheWrite, g.CacheR = max(g.CacheWrite, p.CacheWrite*long), max(g.CacheR, p.CacheR*long)
		}
		return g, found
	}
	g, found := Price{}, false
	if line := claudeLine(id); line != "" {
		g, found = top(line)
	}
	if !found {
		g, _ = top("")
	}
	g.Label, g.Guess = ClaudeLabel(id), true
	return g
}

// claudeOnce sends one request, without retries, and returns the body of a 200. It is for the Settings page, where
// somebody is waiting for the reason.
func claudeOnce(ctx context.Context, key, method, path string, body io.Reader) ([]byte, error) {
	hr, err := http.NewRequestWithContext(ctx, method, anthropicBaseURL()+path, body)
	if err != nil {
		return nil, err
	}
	hr.Header.Set("x-api-key", key)
	hr.Header.Set("anthropic-version", "2023-06-01")
	hr.Header.Set("content-type", "application/json")
	resp, err := (&http.Client{Timeout: time.Minute}).Do(hr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		return nil, keyHidden(claudeErrorOf(resp.StatusCode, raw), key) // a service can repeat the key it was sent
	}
	return raw, err
}

// ListClaudeModels reads the models this key can use, newest first. Retired ones are not in it.
func ListClaudeModels(ctx context.Context, key string) ([]ClaudeModel, error) {
	raw, err := claudeOnce(ctx, key, "GET", "/v1/models?"+url.Values{"limit": {"1000"}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data []struct {
			ID        string `json:"id"`
			Name      string `json:"display_name"`
			Line      string `json:"line"`
			Lifecycle string `json:"lifecycle"`
			Created   string `json:"created_at"`
			Retires   string `json:"retires_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the Claude API sent a model list that cannot be read (%v)", err)
	}
	sort.SliceStable(out.Data, func(i, j int) bool { return out.Data[i].Created > out.Data[j].Created })
	list, seen := []ClaudeModel{}, map[string]bool{}
	for _, d := range out.Data {
		if !claudeIDRe.MatchString(d.ID) || seen[d.ID] || d.Lifecycle == "retired" || len(list) >= 200 {
			continue
		}
		seen[d.ID] = true
		m := ClaudeModel{ID: d.ID, Label: strings.TrimSpace(d.Name), Line: d.Line}
		if m.Label == "" || len(m.Label) > 100 {
			m.Label = ClaudeLabel(d.ID)
		}
		if m.Line == "" {
			m.Line = claudeLine(d.ID)
		}
		if d.Lifecycle == "deprecated" {
			m.Retires = "soon"
			if len(d.Retires) >= 10 {
				m.Retires = d.Retires[:10]
			}
		}
		list = append(list, m)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("the Claude API sent an empty model list")
	}
	return list, nil
}

// PingClaude asks the model for the shortest possible answer: the only way to learn that the account has credit
// left and that the key may use this model.
func PingClaude(ctx context.Context, key, model string) error {
	b, _ := json.Marshal(map[string]any{"model": model, "max_tokens": 1, "messages": []map[string]string{{"role": "user", "content": "Say OK."}}})
	_, err := claudeOnce(ctx, key, "POST", "/v1/messages", strings.NewReader(string(b)))
	return err
}

// ClaudeStatus is the HTTP status of an error the Claude API answered with, or 0 when it did not answer.
func ClaudeStatus(err error) (status int, message string) {
	if ce, ok := err.(*claudeError); ok {
		return ce.Status, ce.Message
	}
	return 0, ""
}
