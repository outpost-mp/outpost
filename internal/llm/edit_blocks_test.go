package llm

import (
	"reflect"
	"testing"
)

func TestEditBlocks(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want []EditBlock
	}{
		"one": {"Sure:\n<<<EDIT a.md>>>\n<<<OLD>>>\nold\n\n<<<NEW>>>\nnew\nmore\n<<<END>>>\nDone.", []EditBlock{{"a.md", "old\n", "new\nmore"}}},
		"two files": {"<<<EDIT a.md>>>\n<<<OLD>>>\na\n<<<NEW>>>\nb\n<<<END>>>\n<<<FILE c.md>>>\nx\n<<<END>>>\n<<<EDIT b.md>>>\r\n<<<OLD>>>\r\nc\r\n<<<NEW>>>\r\n<<<END>>>",
			[]EditBlock{{"a.md", "a", "b"}, {"b.md", "c", ""}}},
		"two places in one block": {"<<<EDIT a.md>>>\n<<<OLD>>>\na\n<<<NEW>>>\nb\n<<<OLD>>>\nc\n<<<NEW>>>\nd\n<<<END>>>", []EditBlock{{"a.md", "a", "b"}, {"a.md", "c", "d"}}},
		"each with its end":       {"<<<EDIT a.md>>>\n<<<OLD>>>\na\n<<<NEW>>>\nb\n<<<END>>>\n<<<OLD>>>\nc\n<<<NEW>>>\nd\n<<<END>>>", []EditBlock{{"a.md", "a", "b"}, {"a.md", "c", "d"}}},
		"the marker in the text":  {"<<<EDIT a.md>>>\n<<<OLD>>>\nend with <<<END>>> here\n<<<NEW>>>\nend with <<<END>>> there\n<<<END>>>", []EditBlock{{"a.md", "end with <<<END>>> here", "end with <<<END>>> there"}}},
		"cut off":                 {"<<<EDIT a.md>>>\n<<<OLD>>>\na\n<<<NEW>>>\nb", nil},
		"no new text":             {"<<<EDIT a.md>>>\n<<<OLD>>>\na\n<<<END>>>", nil},
		"none":                    {"<<<OK>>>", nil},
	} {
		if got := (&Response{Text: c.text}).EditBlocks(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	whole := "<<<EDIT a.md>>>\n<<<OLD>>>\na\n<<<NEW>>>\nb\n<<<END>>>\n"
	for text, broken := range map[string]bool{whole: false, whole + "<<<EDIT a.md>>>\n<<<OLD>>>\nc": true, "<<<EDIT a.md>>>\n<<<OLD>>>\nc\n<<<NEW>>>\nd\n" + whole: true, whole + "<<<OLD>>>\nc": true} {
		if got := (&Response{Text: text}).BrokenEdits()["a.md"]; got != broken {
			t.Errorf("%q: %v", text, got)
		}
	}
	if !(&Response{Text: whole, Cut: true}).BrokenEdits()["a.md"] {
		t.Error("an answer that broke off after a block counts as all there")
	}
}
