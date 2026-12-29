package main

// Constrained JSON for local planners, only as a retry (idea 8, owner's
// choice): when a local model's plan is not valid JSON, the next attempt asks
// llama-server to hold the answer to the plan's shape with a JSON schema. The
// first attempt stays free, so models that work today are not changed, and a
// llama.cpp build without schema support simply answers without it.

import "encoding/json"

// parseError marks an answer that was not valid JSON.
type parseError struct{ err error }

func (e *parseError) Error() string { return e.err.Error() }
func (e *parseError) Unwrap() error { return e.err }

func (t *Task) cloudPlanner() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return isCloudPlanner(t.Planner)
}

// planSchemaFor builds the JSON schema for the answers the planner may give: a
// plan always, questions only while the planner may still ask, and a request
// for files only while the index is in use. Limits sit in the grammar, where a
// small model cannot break them: at most 12 subtasks, 2 questions with 2 to 4
// options, 6 assumptions. Subtasks may be empty (a plan that only deletes or
// renames) and files may be empty (an investigate subtask), so those have no
// minimum here; validatePlan still checks them.
func planSchemaFor(mayAsk, wantFiles bool) json.RawMessage {
	str := map[string]any{"type": "string"}
	// Every list has a limit: held to a shape, a small model can add items to an open one until the length limit.
	upTo := func(n int) map[string]any { return map[string]any{"type": "array", "items": str, "maxItems": n} }
	obj := func(required []string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "required": required, "properties": props}
	}
	plan := obj([]string{"title", "summary", "subtasks"}, map[string]any{
		"title": str, "summary": str, "language": str,
		"setup_command": str, "test_command": str, "build_command": str,
		"artifacts":    upTo(20),
		"preview_page": str, "preview_command": str, "preview_url": str,
		"note": str,
		"assumptions": map[string]any{"type": "array", "maxItems": 6, "items": obj([]string{"topic", "choice"}, map[string]any{
			"topic": str, "choice": str, "options": upTo(5)})},
		"delete": upTo(40), "rewrite": upTo(12),
		"rename": map[string]any{"type": "array", "maxItems": 40, "items": obj([]string{"from", "to"}, map[string]any{"from": str, "to": str})},
		"subtasks": map[string]any{"type": "array", "maxItems": 12, "items": obj([]string{"id", "title", "files", "instructions"}, map[string]any{
			"id": str, "title": str, "files": upTo(12), "depends_on": upTo(11), "kind": str,
			"difficulty":   map[string]any{"type": "string", "enum": []string{"easy", "normal", "hard"}},
			"instructions": str})},
	})
	branches := []any{plan}
	if mayAsk {
		branches = append(branches, obj([]string{"questions"}, map[string]any{
			"questions": map[string]any{"type": "array", "maxItems": 2, "items": obj([]string{"id", "question", "options"}, map[string]any{
				"id": str, "question": str,
				"options": map[string]any{"type": "array", "minItems": 2, "maxItems": 4, "items": str},
				"multi":   map[string]any{"type": "boolean"}, "recommended": upTo(4)})},
			"note": str}))
	}
	if wantFiles {
		branches = append(branches, obj([]string{"need_files"}, map[string]any{
			"need_files": map[string]any{"type": "array", "maxItems": 12, "items": str}}))
	}
	var schema any = plan
	if len(branches) > 1 {
		schema = map[string]any{"anyOf": branches}
	}
	b, _ := json.Marshal(schema)
	return b
}

// planSchema accepts all three answers (the old name, kept for callers that do not know the task's state).
var planSchema = planSchemaFor(true, true)
