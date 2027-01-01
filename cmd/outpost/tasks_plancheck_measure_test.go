package main

// Measures the plan check with a real model on saved plans. Not part of the normal tests: it runs only with
// OUTPOST_PLAN_CHECK_URL set (testing/task_grade/README.md, "Measuring the plan check").

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type planCase struct {
	Name    string `json:"name"`
	Request string `json:"request"`
	Plan    *Plan  `json:"plan"`
	Wrong   string `json:"wrong"` // what the plan gets wrong, "" when it is right
	About   string `json:"about"` // words of the sentence it goes against
}

func TestMeasurePlanCheck(t *testing.T) {
	url := os.Getenv("OUTPOST_PLAN_CHECK_URL")
	if url == "" {
		t.Skip("OUTPOST_PLAN_CHECK_URL is not set")
	}
	data, err := os.ReadFile(os.Getenv("OUTPOST_PLAN_CHECK_CASES"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []planCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	client := http.DefaultClient
	if f := os.Getenv("OUTPOST_LAB_FINGERPRINT"); f != "" {
		client = &http.Client{Transport: &http.Transport{TLSClientConfig: pinnedTLS(strings.ToLower(strings.ReplaceAll(f, ":", "")))}}
	}
	earlier, err := earlierPlanDiffs(os.Getenv("OUTPOST_PLAN_CHECK_FOUND"))
	if err != nil {
		t.Fatal(err)
	}
	only := os.Getenv("OUTPOST_PLAN_CHECK_ONLY")
	for _, k := range cases {
		if only != "" && !strings.Contains(","+only+",", ","+k.Name+",") {
			continue
		}
		start := time.Now()
		calls := 0
		ask := func(r llmRequest) (string, error) {
			calls++
			body := map[string]any{"model": os.Getenv("OUTPOST_PLAN_CHECK_MODEL"), "temperature": r.Temperature, "max_tokens": r.MaxTokens,
				"messages": []map[string]string{{"role": "system", "content": r.System}, {"role": "user", "content": r.User}}}
			if r.JSONSchema != nil { // as nodeCall does: the form holds only the answer
				body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "answer", "schema": r.JSONSchema}}
				body["reasoning_effort"] = "none"
				body["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
			}
			b, _ := json.Marshal(body)
			req, _ := http.NewRequest("POST", url, bytes.NewReader(b))
			req.Header.Set("Content-Type", "application/json")
			if key := os.Getenv("OUTPOST_LAB_TOKEN"); key != "" {
				req.Header.Set("Authorization", "Bearer "+key)
			}
			resp, err := client.Do(req)
			if err != nil {
				return "", err
			}
			defer resp.Body.Close()
			var out struct {
				Choices []struct {
					Finish  string `json:"finish_reason"`
					Message struct {
						Content string `json:"content"`
						Think   string `json:"reasoning_content"`
					} `json:"message"`
				} `json:"choices"`
				Usage struct {
					Completion int `json:"completion_tokens"`
				} `json:"usage"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Choices) == 0 {
				return "", fmt.Errorf("%s: %v", resp.Status, err)
			}
			if f := os.Getenv("OUTPOST_PLAN_CHECK_LOG"); f != "" {
				if w, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
					fmt.Fprintf(w, "##### %s call %d (%d tokens, %s)\n--- user\n%s\n--- thinking\n%s\n--- answer\n%s\n\n", k.Name, calls, out.Usage.Completion, out.Choices[0].Finish, r.User, out.Choices[0].Message.Think, out.Choices[0].Message.Content)
					w.Close()
				}
			}
			return out.Choices[0].Message.Content, nil
		}
		var found, kept []PlanDiff
		var err error
		if earlier != nil {
			found = earlier[k.Name]
			kept, err = decidePlanDiffs(k.Request, found, askPlanCheck(ask))
		} else {
			found, kept, err = comparePlan(k.Request, k.Plan, func() bool { return true }, ask)
		}
		hit := func(ds []PlanDiff) bool {
			for _, d := range ds {
				if k.About != "" && strings.Contains(oneLine(d.Request), k.About) {
					return true
				}
			}
			return false
		}
		fmt.Printf("CASE %s wrong=%t found=%d kept=%d hit_first=%t hit=%t %ds err=%v\n", k.Name, k.Wrong != "", len(found), len(kept), hit(found), hit(kept), int(time.Since(start).Seconds()), err)
		for _, d := range found {
			b, _ := json.Marshal(d)
			fmt.Printf("   kept=%t %s\n", slices.Contains(kept, d), b)
		}
	}
}

// earlierPlanDiffs reads the differences that an earlier run printed, so that the last calls can be measured alone.
func earlierPlanDiffs(file string) (map[string][]PlanDiff, error) {
	if file == "" {
		return nil, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out, name := map[string][]PlanDiff{}, ""
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "CASE "); ok {
			name, _, _ = strings.Cut(rest, " ")
		} else if _, diff, ok := strings.Cut(line, " {"); ok && strings.HasPrefix(line, "   kept=") {
			var d PlanDiff
			if err := json.Unmarshal([]byte("{"+diff), &d); err != nil {
				return nil, err
			}
			out[name] = append(out[name], d)
		}
	}
	return out, nil
}
