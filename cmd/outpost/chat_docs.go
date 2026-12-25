package main

// Documents in chat: the 📎 button takes PDF, DOCX, XLSX, ODT, CSV, JSON and other
// text or code files besides images. The controller reads each into text when the message is sent
// (docextract.go) and keeps the text next to the chat (<chat>-docs/); the
// message shows a chip with what was read, and the text goes to the model with
// the message every time the conversation is answered.

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

const (
	maxChatDocs     = 5
	maxChatDocBytes = 25 << 20 // all documents of one message, as uploaded
)

type chatDoc struct {
	info DocInfo
	text string
	raw  []byte // the uploaded file; kept next to the text when small enough, so Run code edits the real file
}

// maxDocOrig is the largest uploaded document kept as it is for Run code (the same cap as a file the code returns).
const maxDocOrig = 8 << 20

// readChatDocs decodes and reads the documents sent with a message.
func readChatDocs(in []imageUpload) ([]chatDoc, error) {
	if len(in) > maxChatDocs {
		return nil, fmt.Errorf("at most %d documents per message", maxChatDocs)
	}
	var out []chatDoc
	total := 0
	for _, u := range in {
		name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(u.Name), "\\", "/"))
		if docKind(name) == "" && !isTextFile(name) {
			return nil, fmt.Errorf("%s: attach PDF, Word, Excel, PowerPoint, OpenDocument, RTF, EPUB, zip, CSV, JSON or other text and code files", name)
		}
		data := u.Data
		if strings.HasPrefix(data, "data:") {
			if i := strings.Index(data, ","); i >= 0 {
				data = data[i+1:]
			}
		}
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil || len(raw) == 0 {
			return nil, fmt.Errorf("%s could not be read: it may be damaged, so open it, save it again and attach that", name)
		}
		if total += len(raw); total > maxChatDocBytes {
			return nil, fmt.Errorf("documents in one message are limited to %d MB", maxChatDocBytes>>20)
		}
		text, info, err := extractDocument(name, raw)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(text) == "" && info.Warning == "" {
			info.Warning = "No text was found in this file."
		}
		info.Web = u.Web
		out = append(out, chatDoc{info, text, raw})
	}
	return out, nil
}

func (ch *Chat) docsDir() string { return filepath.Join(ch.dir, ch.ID+"-docs") }

// saveDocs writes the documents' text for message id and returns their infos. Called with ch.mu held.
func (ch *Chat) saveDocs(id string, docs []chatDoc) []DocInfo {
	if len(docs) == 0 {
		return nil
	}
	os.MkdirAll(ch.docsDir(), 0o700)
	var out []DocInfo
	for i, d := range docs {
		d.info.File = fmt.Sprintf("%s-%d.txt", id, i+1)
		if err := writeFileAtomic(filepath.Join(ch.docsDir(), d.info.File), []byte(d.text), 0o600); err != nil {
			d.info.Warning = "The text could not be saved: " + err.Error()
			d.info.File = ""
		}
		if len(d.raw) > 0 && len(d.raw) <= maxDocOrig && !d.info.Web {
			d.info.Orig = fmt.Sprintf("%s-%d.orig", id, i+1)
			if writeFileAtomic(filepath.Join(ch.docsDir(), d.info.Orig), d.raw, 0o600) != nil {
				d.info.Orig = ""
			}
		}
		out = append(out, d.info)
	}
	return out
}

// chatHasWebDocs: some message of the chat has a document that came from a link.
func chatHasWebDocs(ch *Chat) bool {
	if ch == nil {
		return false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return docsFromWeb(ch.Messages)
}

func docsFromWeb(msgs []ChatMsg) bool {
	for _, m := range msgs {
		for _, d := range m.Docs {
			if d.Web {
				return true
			}
		}
	}
	return false
}

// chatOutside: this turn may not start work on its own: the chat has a document added from a link, or
// the newest user message carries outside text (a thread brief or report from a marked answer).
func chatOutside(ch *Chat) bool {
	if ch == nil {
		return false
	}
	if chatHasWebDocs(ch) {
		return true
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return recentOutsideLocked(ch)
}

// recentOutsideLocked is chatOutside without the documents: an answer of the last turns read outside text, and a later
// one may repeat it without a mark of its own. ch.mu is held.
func recentOutsideLocked(ch *Chat) bool {
	if ch.opinionOutside {
		return true
	}
	// Outside text read in one answer is still in the history on the next turns: the mark of any message
	// within the last outsideTurns user turns counts (AT-2), not only the newest user message's.
	turns := 0
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		m := ch.Messages[i]
		if m.Outside {
			return true
		}
		if m.Role == "user" {
			if turns++; turns >= outsideTurns {
				break
			}
		}
	}
	return false
}

// lastUserOutside: the newest user message carries the mark (a thread brief or report from a marked answer).
func lastUserOutside(ch *Chat) bool {
	if ch == nil {
		return false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		if ch.Messages[i].Role == "user" && len(ch.Messages[i].Tasks) == 0 { // not one that only started a task
			return ch.Messages[i].Outside
		}
	}
	return false
}

// outsideTurns is how many user turns an answer's outside mark lasts: the next outsideTurns-1 requests still ask first.
const outsideTurns = 3

// outsideFlag records, for one answer, that it used outside text (a web look-up, a connector reply, a cloud
// search brief). chat.go copies it onto the saved message so the next turns see it (chatOutside).
type outsideFlag struct{ v atomic.Bool }

type outsideKey struct{}

func outsideFrom(ctx context.Context) *outsideFlag {
	f, _ := ctx.Value(outsideKey{}).(*outsideFlag)
	return f
}

func (f *outsideFlag) set() {
	if f != nil {
		f.v.Store(true)
	}
}

func (f *outsideFlag) get() bool { return f != nil && f.v.Load() }

// docOrig returns the uploaded file itself, or nil when it was not kept (older chats, large files, documents from a link).
func (ch *Chat) docOrig(d DocInfo) []byte {
	if d.Orig == "" || strings.ContainsAny(d.Orig, `/\`) {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(ch.docsDir(), d.Orig))
	if err != nil {
		return nil
	}
	return b
}

// docText reads a document's saved text.
func (ch *Chat) docText(d DocInfo) string {
	if d.File == "" || strings.ContainsAny(d.File, `/\`) {
		return "(the text of this document is not available)"
	}
	b, err := os.ReadFile(filepath.Join(ch.docsDir(), d.File))
	if err != nil {
		return "(the text of this document is not available)"
	}
	return string(b)
}

// clipForContext cuts any message longer than limit characters (a long
// document) so the conversation fits the node's context. Once the whole
// conversation is longer than budget characters, the long messages before
// the newest are cut to a quarter of that, to leave room for what follows.
//
// A message is cut the same way on every turn until that point: it used to be
// cut to the quarter as soon as it was no longer the newest, so the second
// message of a chat with a long document changed the prompt in the middle
// and the node read everything after it again (lab runs 4 to 7, 2026-12-12),
// even when there was room for the document as it was. budget 0 keeps that
// older rule, for a prompt that is sent once.
func clipForContext(msgs []ChatMessage, limit, budget int) {
	cut := func(i, keep int) {
		if len(msgs[i].Content) > keep {
			msgs[i].Content = strings.ToValidUTF8(msgs[i].Content[:keep], "") + "\n…[cut here: the rest does not fit this model's context window. Say so if the answer needs the part that was cut.]"
		}
	}
	for i := 1; i < len(msgs); i++ {
		cut(i, limit)
	}
	if budget > 0 && chatChars(msgs) <= budget {
		return
	}
	for i := 1; i < len(msgs)-1; i++ {
		cut(i, limit/4)
	}
}

// handleChatDoc returns the text read from one document (the chip's "Text" link).
func (c *Controller) handleChatDoc(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	name := filepath.Base(r.URL.Query().Get("file"))
	if !strings.HasSuffix(name, ".txt") {
		writeJSON(w, 404, map[string]string{"error": gone("document")})
		return
	}
	raw, err := os.ReadFile(filepath.Join(ch.docsDir(), name))
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": gone("document")})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(raw)
}
