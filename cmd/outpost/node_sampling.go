package main

import "strings"

// samplingDefaults are the sampler settings the model makers recommend for a model family
// (from their model cards), for the settings a caller did not choose. llama-server's own
// defaults (temperature 0.8, top-k 40) are tuned for nothing in particular, and models
// such as Qwen3 and Gemma answer noticeably better, and loop less, with their own. An
// unknown family gets nothing, so llama-server's defaults apply as before. name is the
// loaded model's name; noThink says the call asks a thinking model not to think.
func samplingDefaults(name string, noThink bool) map[string]any {
	n := strings.ToLower(name)
	has := func(s ...string) bool {
		for _, x := range s {
			if strings.Contains(n, x) {
				return true
			}
		}
		return false
	}
	switch {
	case has("embed"):
		return nil
	case has("coder", "qwen2.5"):
		return map[string]any{"temperature": 0.7, "top_p": 0.8, "top_k": 20, "min_p": 0.0, "repeat_penalty": 1.05}
	case has("qwen3", "qwen-3", "qwq"):
		if noThink {
			return map[string]any{"temperature": 0.7, "top_p": 0.8, "top_k": 20, "min_p": 0.0}
		}
		return map[string]any{"temperature": 0.6, "top_p": 0.95, "top_k": 20, "min_p": 0.0}
	case has("gemma"):
		return map[string]any{"temperature": 1.0, "top_p": 0.95, "top_k": 64, "min_p": 0.0}
	case has("gpt-oss"):
		return map[string]any{"temperature": 1.0, "top_p": 1.0, "top_k": 0}
	case has("devstral", "mistral", "ministral"):
		return map[string]any{"temperature": 0.15}
	case has("deepseek"):
		return map[string]any{"temperature": 0.6, "top_p": 0.95}
	case has("llama"):
		return map[string]any{"temperature": 0.6, "top_p": 0.9}
	}
	return nil
}

// applySampling adds the family defaults to a request body for every key the caller left out.
func applySampling(body map[string]any, name string, noThink bool) {
	for k, v := range samplingDefaults(name, noThink) {
		if _, set := body[k]; !set {
			body[k] = v
		}
	}
}
