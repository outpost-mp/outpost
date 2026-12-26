package main

// Documents in requests to the OpenAI and Anthropic APIs (a PDF, a Word file, plain text). A local model reads text only, so
// the text is taken out here, as for a document added to a chat. What cannot be read leaves a note in its place: dropped
// without a word, the model answered as if there had been no document. It is a note and no refusal, because clients send the
// whole conversation again each turn, and one such file would fail them all.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"path"
	"strings"
)

func apiDocNote(name, why string) string {
	return "[document " + clipText(name, 200) + " omitted: " + why + "]"
}

// apiDoc is the text for a document sent as base64 or as a data: address. media and name may be empty.
func apiDoc(name, media, data string) string {
	if rest, ok := strings.CutPrefix(data, "data:"); ok {
		head, body, _ := strings.Cut(rest, ",")
		media, data = firstNonEmpty(strings.TrimSuffix(head, ";base64"), media), body
	}
	name = path.Base(strings.ReplaceAll(firstNonEmpty(strings.TrimSpace(name), "document"), `\`, "/"))
	if docKind(name) == "" && !textExts[strings.ToLower(path.Ext(name))] { // a title: the kind of file is only in the media type
		name += apiDocExt(media)
	}
	if data == "" {
		return apiDocNote(name, "only a document sent in the request itself is read, not a file id or a web address")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.NewReplacer("\n", "", "\r", "", " ", "").Replace(data))
	if err != nil {
		return apiDocNote(name, "its data is not valid base64")
	}
	text, info, err := extractDocument(name, raw)
	switch {
	case err != nil:
		return apiDocNote(name, err.Error())
	case text == "":
		return apiDocNote(name, firstNonEmpty(info.Warning, "it holds no text"))
	}
	if info.Warning != "" {
		text += "\n[" + info.Warning + "]"
	}
	return docBlock(info, text)
}

func apiDocExt(media string) string {
	t, _, _ := mime.ParseMediaType(media)
	switch t {
	case "application/pdf":
		return ".pdf"
	case "application/msword":
		return ".doc"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return ".docx"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return ".xlsx"
	case "application/vnd.openxmlformats-officedocument.presentationml.presentation":
		return ".pptx"
	case "text/html":
		return ".html"
	case "text/csv":
		return ".csv"
	case "text/markdown":
		return ".md"
	}
	return ".txt"
}

// antSource is where a block's data is. In a search_result it is only the name of the place.
type antSource struct {
	Type      string          `json:"type"`
	MediaType string          `json:"media_type"`
	Data      string          `json:"data"`
	URL       string          `json:"url"`
	Content   json.RawMessage `json:"content"`
}

func (s *antSource) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &s.URL)
	}
	type plain antSource
	return json.Unmarshal(b, (*plain)(s))
}

// antDoc is the text for a document or search_result block of the Anthropic API.
func antDoc(b antBlock) string {
	name := firstNonEmpty(b.Title, "document")
	if b.Type == "search_result" {
		inner, _ := antBlocks(b.Content)
		from := ""
		if b.Source != nil {
			from = b.Source.URL
		}
		return docBlock(DocInfo{Name: firstNonEmpty(b.Title, from, "search result"), Kind: "text"}, antText(inner))
	}
	if b.Source == nil {
		return apiDocNote(name, "it has no source")
	}
	switch b.Source.Type {
	case "text":
		return docBlock(DocInfo{Name: name, Kind: "text"}, antContext(b)+b.Source.Data)
	case "content":
		inner, err := antBlocks(b.Source.Content)
		if err != nil {
			return apiDocNote(name, err.Error())
		}
		text := antText(inner)
		for _, in := range inner {
			if in.Type == "image" {
				text += "\n" + toolImageNote
			}
		}
		return docBlock(DocInfo{Name: name, Kind: "text"}, antContext(b)+text)
	}
	return antContext(b) + apiDoc(b.Title, b.Source.MediaType, b.Source.Data)
}

func antContext(b antBlock) string {
	if b.Context == "" {
		return ""
	}
	return "About this document: " + b.Context + "\n\n"
}

var errAPIAudio = errors.New("sound in a message is not supported: send its text instead")
