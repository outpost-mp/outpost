package importer

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The apps, as people know them.
const (
	Claude     = "Claude"
	ClaudeCode = "Claude Code"
	ChatGPT    = "ChatGPT"
	Codex      = "Codex"
	Gemini     = "Gemini"
	GeminiCLI  = "Gemini CLI"
	Copilot    = "Microsoft Copilot"
	Grok       = "Grok"
	DeepSeek   = "DeepSeek"
	Mistral    = "Mistral"
	Perplexity = "Perplexity"
	OpenWebUI  = "Open WebUI"
	LMStudio   = "LM Studio"
	Cursor     = "Cursor"
	otherApp   = "another app"
)

var (
	chatFile    = regexp.MustCompile(`(?i)^(conversations|shared_conversations|prod-grok-backend|chat-export)([-_ (].*)?\.json$`)
	oneChatFile = regexp.MustCompile(`(?i)^chat-[0-9a-f-]{8,}\.json$`)
	perplexFile = regexp.MustCompile(`(?i)^conversations-\d{8}_\d{6}-[0-9a-f]+\.json$`)
	myActivity  = regexp.MustCompile(`(?i)^(my ?activity)\.json$`)
	copilotCSV  = regexp.MustCompile(`(?i)^copilot.*activity.*\.csv$`)
	anyJSON     = regexp.MustCompile(`(?i)\.json$`)
	folderConvo = regexp.MustCompile(`(?i)(^|/)conversations/[^/]+\.json$`)
)

// chats reads the chats in f, if it is a file of chats.
func (s *scan) chats(f *File) error {
	if ignored.MatchString(f.Path) {
		return nil
	}
	b := f.base()
	var err error
	switch {
	case b == "shared_conversations.json": // titles of shared links only
		return nil
	case strings.HasSuffix(b, ".conversation.json"):
		err = s.whole(f, s.lmStudio)
	case oneChatFile.MatchString(b):
		err = s.whole(f, s.mistral)
	case myActivity.MatchString(b):
		err = s.gemini(f)
	case copilotCSV.MatchString(b):
		err = s.copilot(f)
	case chatFile.MatchString(b) || folderConvo.MatchString(f.Path) || anyJSON.MatchString(b) && !strings.Contains(f.Path, "/") && !knownSetting(b):
		err = s.list(f)
	default:
		return nil
	}
	var stop stopErr
	switch {
	case err == nil:
	case errors.As(err, &stop):
		return stop.error
	case s.ctx.Err() != nil:
		return s.ctx.Err()
	case errors.Is(err, errTooBig):
		s.found.note("%s holds a chat that is too large to read; what comes after it in that file is left out.", short(f.Path))
	default:
		s.found.note("%s is damaged or not complete; what could be read of it is listed.", short(f.Path))
	}
	return nil
}

func short(p string) string { return clip(p, 80) }

// stopErr carries an error of the caller's through the reading of a file.
type stopErr struct{ error }

func (s *scan) give(c *Chat) error {
	if err := s.emit(c); err != nil {
		return stopErr{err}
	}
	return nil
}

func (s *scan) whole(f *File, read func(f *File, raw []byte) error) error {
	b, err := f.readSmall(maxElem)
	if err != nil {
		return err
	}
	if !json.Valid(b) {
		return errors.New("not JSON")
	}
	return read(f, b)
}

// list reads a file that holds many chats, each recognized by its own shape.
func (s *scan) list(f *File) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	perplex := perplexFile.MatchString(f.base())
	err = eachElem(rc, []string{"conversations", "chats", "threads", "data", "projects"}, func(key string, raw json.RawMessage) error {
		o := toObj(raw)
		if o == nil {
			return nil
		}
		if key == "projects" {
			if !s.only {
				s.looseProject(Grok, o)
			}
			return nil
		}
		c := s.convert(o, perplex)
		if c == nil {
			return nil
		}
		return s.give(c)
	})
	if errors.Is(err, errNotList) {
		return nil
	}
	if err == nil && folderConvo.MatchString(f.Path) { // one chat a file
		return s.whole(f, func(_ *File, raw []byte) error {
			if o := toObj(raw); o != nil {
				if c := s.convert(o, false); c != nil {
					return s.give(c)
				}
			}
			return nil
		})
	}
	return err
}

// convert turns one entry of a list into a chat, or answers nil when it is none that is known.
func (s *scan) convert(o obj, perplex bool) *Chat {
	switch {
	case o.has("chat_messages"):
		return claudeChat(o)
	case len(o.obj("mapping")) > 0:
		return s.mapped(o)
	case o.has("conversation") && o.has("responses"):
		return grokChat(o)
	case o.obj("chat").has("history") || o.obj("history").has("messages"):
		return openWebUIChat(o)
	}
	return looseChat(o, perplex)
}

func claudeChat(o obj) *Chat {
	c := &Chat{Key: "claude:" + o.str("uuid", "id"), Source: Claude, Title: o.str("name", "title"), Created: o.time("created_at"), Updated: o.time("updated_at")}
	for _, v := range o.list("chat_messages") {
		m := asObj(v)
		role := side(m.str("sender", "role"))
		var parts []string
		for _, p := range m.list("content") {
			if b := asObj(p); b.str("type") == "text" { // thinking and tool calls are left out
				parts = append(parts, b.str("text"))
			}
		}
		text := strings.Join(parts, "\n\n")
		if len(m.list("content")) == 0 {
			text = m.str("text")
		}
		for _, a := range upTo(50, m.list("attachments")) {
			at := asObj(a)
			text += attached(at.str("file_name", "name"))
			if body := at.str("extracted_content"); body != "" {
				text += "\n\n" + fence(clip(body, 20_000))
			}
		}
		for _, a := range upTo(50, m.list("files")) {
			text += attached(asObj(a).str("file_name", "name"))
		}
		c.Messages = append(c.Messages, Msg{role, text, m.time("created_at")})
	}
	return c
}

// fence quotes text as a code block that the text itself cannot close.
func fence(s string) string {
	f := "```"
	for strings.Contains(s, f) {
		f += "`"
	}
	return f + "\n" + s + "\n" + f
}

// upTo is the start of a list that is joined piece by piece.
func upTo(n int, l []any) []any { return l[:min(n, len(l))] }

func attached(name string) string {
	if name = oneLine(name, 120); name == "" {
		return ""
	}
	return "\n\n[Attached: " + name + "]"
}

func side(role string) string {
	switch strings.ToLower(role) {
	case "user", "human", "request":
		return "user"
	}
	return "assistant"
}

// walk follows a chat kept as a tree from its last message up to its first, and answers the ids in reading order.
func walk(last string, up func(id string) (parent string, ok bool)) []string {
	var ids []string
	seen := map[string]bool{}
	for id := last; id != "" && !seen[id]; {
		parent, ok := up(id)
		if !ok {
			break
		}
		seen[id] = true
		ids = append(ids, id)
		id = parent
	}
	slices.Reverse(ids)
	return ids
}

// mapped reads the tree that ChatGPT and DeepSeek both keep under "mapping".
func (s *scan) mapped(o obj) *Chat {
	nodes := o.obj("mapping")
	last := o.str("current_node")
	deep := false
	parent := func(n obj) string { p, _ := n["parent"].(string); return p }
	isParent := map[string]bool{}
	for _, v := range nodes {
		n := asObj(v)
		isParent[parent(n)] = true
		deep = deep || n.obj("message").has("fragments")
	}
	if _, ok := nodes[last]; !ok { // the newest message that nothing follows
		var at time.Time
		last = ""
		for _, id := range sortedKeys(nodes) {
			if isParent[id] {
				continue
			}
			if t := asObj(nodes[id]).obj("message").time("create_time", "inserted_at"); last == "" || !t.Before(at) {
				last, at = id, t
			}
		}
	}
	ids := walk(last, func(id string) (string, bool) {
		n := asObj(nodes[id])
		return parent(n), n != nil
	})
	c := &Chat{Title: o.str("title"), Created: o.time("create_time", "inserted_at"), Updated: o.time("update_time", "updated_at")}
	id := o.str("id", "conversation_id", "uuid")
	if deep {
		c.Key, c.Source = "deepseek:"+id, DeepSeek
	} else {
		c.Key, c.Source = "chatgpt:"+id, ChatGPT
	}
	for _, id := range ids {
		m := asObj(nodes[id]).obj("message")
		if m == nil {
			continue
		}
		if deep {
			c.Messages = append(c.Messages, deepSeekMsgs(m)...)
			continue
		}
		if x, ok := s.chatGPTMsg(m); ok {
			c.Messages = append(c.Messages, x)
		}
	}
	return c
}

func sortedKeys(o obj) []string {
	l := make([]string, 0, len(o))
	for k := range o {
		l = append(l, k)
	}
	slices.Sort(l)
	return l
}

func deepSeekMsgs(m obj) (out []Msg) {
	at := m.time("inserted_at", "create_time")
	for _, v := range m.list("fragments") {
		f := asObj(v)
		switch f.str("type") {
		case "REQUEST":
			out = append(out, Msg{"user", f.str("content"), at})
		case "RESPONSE":
			out = append(out, Msg{"assistant", f.str("content"), at})
		case "FILE":
			out = append(out, Msg{"user", strings.TrimSpace(attached(f.str("file_name", "name"))), at})
		}
	}
	return out
}

// Marks that ChatGPT leaves in its text for links and pictures, which mean nothing outside it.
var gptMarks = regexp.MustCompile("\ue200[^\ue201]*\ue201|[\ue200-\ue206]|【[^】]{0,40}†[^】]{0,80}】")

func (s *scan) chatGPTMsg(m obj) (Msg, bool) {
	content, meta := m.obj("content"), m.obj("metadata")
	role := m.obj("author").str("role")
	kind := content.str("content_type")
	if !s.only { // what it was told about the person, which it keeps inside the chats
		about := firstText(content.str("user_profile"), meta.obj("user_context_message_data").str("about_user_message"))
		how := firstText(content.str("user_instructions"), meta.obj("user_context_message_data").str("about_model_message"))
		s.chatGPTInstructions(about, how)
		if to := m.str("recipient"); role == "assistant" && (to == "bio" || strings.HasPrefix(to, "bio.")) {
			s.facts(ChatGPT, "", joinParts(content))
		}
	}
	if role != "user" && role != "assistant" || meta.yes("is_visually_hidden_from_conversation") || kind == "user_editable_context" {
		return Msg{}, false
	}
	if to := m.str("recipient"); role == "assistant" && to != "" && to != "all" { // a tool call
		return Msg{}, false
	}
	if kind != "" && kind != "text" && kind != "multimodal_text" {
		return Msg{}, false
	}
	text := gptMarks.ReplaceAllString(joinParts(content), "")
	for _, a := range upTo(50, meta.list("attachments")) {
		text += attached(asObj(a).str("name"))
	}
	return Msg{role, text, m.time("create_time")}, true
}

func firstText(l ...string) string {
	for _, s := range l {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func joinParts(content obj) string {
	var out []string
	for _, p := range content.list("parts") {
		switch x := p.(type) {
		case string:
			out = append(out, x)
		case map[string]any:
			if t := obj(x).str("text"); t != "" {
				out = append(out, t)
			}
		}
	}
	return strings.Join(out, "\n\n")
}

func (s *scan) chatGPTInstructions(about, how string) {
	s.instructions(ChatGPT, "About you", about)
	s.instructions(ChatGPT, "How to answer", how)
}

func grokChat(o obj) *Chat {
	head := o.obj("conversation")
	c := &Chat{Key: "grok:" + head.str("id", "_id", "conversation_id"), Source: Grok, Title: head.str("title"), Created: head.time("create_time"), Updated: head.time("modify_time")}
	type node struct {
		m      Msg
		parent string
	}
	nodes := map[string]node{}
	last, linked := "", false
	var flat []Msg
	for _, v := range o.list("responses") {
		r := asObj(v)
		if in := r.obj("response"); in != nil {
			r = in
		}
		text := r.str("message")
		if len(r.list("file_attachments")) > 0 && side(r.str("sender")) == "user" {
			text += fmt.Sprintf("\n\n[Attached: %d files]", len(r.list("file_attachments")))
		}
		n := node{Msg{side(r.str("sender")), text, r.time("create_time")}, r.str("parent_response_id")}
		flat = append(flat, n.m)
		if id := r.str("_id", "id"); id != "" {
			if _, ok := nodes[n.parent]; ok {
				linked = true
			}
			nodes[id] = n
			if last == "" || !n.m.At.Before(nodes[last].m.At) {
				last = id
			}
		}
	}
	if linked { // an answer that was written again is there twice: keep the newest line of the chat
		flat = nil
		for _, id := range walk(last, func(id string) (string, bool) { n, ok := nodes[id]; return n.parent, ok }) {
			flat = append(flat, nodes[id].m)
		}
	}
	c.Messages = flat
	return c
}

func openWebUIChat(o obj) *Chat {
	in := o
	if x := o.obj("chat"); x != nil {
		in = x
	}
	h := in.obj("history")
	nodes := h.obj("messages")
	c := &Chat{Key: "openwebui:" + firstText(o.str("id"), in.str("id")), Source: OpenWebUI, Title: firstText(in.str("title"), o.str("title")), Created: o.time("created_at"), Updated: o.time("updated_at")}
	for _, id := range walk(h.str("currentId"), func(id string) (string, bool) {
		n := asObj(nodes[id])
		return n.str("parentId"), n != nil
	}) {
		m := asObj(nodes[id])
		if r := m.str("role"); r == "user" || r == "assistant" {
			text := detailsRE.ReplaceAllString(m.str("content"), "")
			for _, f := range upTo(50, m.list("files")) {
				text += attached(asObj(f).str("name"))
			}
			c.Messages = append(c.Messages, Msg{r, text, m.time("timestamp")})
		}
	}
	if c.Key == "openwebui:" && len(c.Messages) > 0 { // the older form has no id
		c.Key += fmt.Sprint(c.Messages[0].At.Unix(), ":", c.Title)
	}
	return c
}

// detailsRE finds the folded thinking and tool calls that Open WebUI keeps inside an answer.
var detailsRE = regexp.MustCompile(`(?s)<details type="(?:reasoning|tool_calls|code_interpreter)".*?</details>\s*`)

// looseChat reads the shapes that several apps share: a list of messages, or of questions with their answers.
func looseChat(o obj, perplex bool) *Chat {
	src, key := otherApp, "other:"
	if perplex {
		src, key = Perplexity, "perplexity:"
	}
	c := &Chat{Source: src, Title: o.str("title", "name", "thread_title"), Created: o.time("created_at", "create_time", "createdAt", "created"), Updated: o.time("updated_at", "update_time", "updatedAt", "last_updated")}
	id := o.str("id", "uuid", "conversation_id", "context_uuid", "thread_id")
	for _, k := range []string{"messages", "entries", "turns", "conversation", "queries"} {
		for _, v := range o.list(k) {
			m := asObj(v)
			at := m.time("created_at", "create_time", "createdAt", "timestamp", "created", "updated_datetime", "date")
			if q := m.str("query", "query_str", "question"); q != "" {
				c.Messages = append(c.Messages, Msg{"user", q, at}, Msg{"assistant", m.str("answer", "response", "text"), at})
				continue
			}
			switch strings.ToLower(m.str("role", "sender", "author")) {
			case "user", "human", "assistant", "ai", "model", "bot":
				text := m.str("content", "text", "message")
				if text == "" {
					text = joinParts(obj{"parts": m["content"]})
				}
				c.Messages = append(c.Messages, Msg{side(m.str("role", "sender", "author")), text, at})
			}
		}
		if len(c.Messages) > 0 {
			break
		}
	}
	if len(c.Messages) == 0 {
		return nil
	}
	if id == "" {
		id = fmt.Sprint(c.Created.Unix(), ":", oneLine(c.Messages[0].Text, 80))
	}
	c.Key = key + id
	return c
}

// mistral reads one file of Mistral's export: a list of messages without a title.
func (s *scan) mistral(f *File, raw []byte) error {
	var l []any
	if crowded(raw) || json.Unmarshal(raw, &l) != nil {
		if o := toObj(raw); o != nil {
			l = o.list("messages")
		}
	}
	c := &Chat{Key: "mistral:" + strings.TrimSuffix(f.base(), ".json"), Source: Mistral}
	for _, v := range l {
		m := asObj(v)
		r := m.str("role")
		if r != "user" && r != "assistant" {
			continue
		}
		text := m.str("content")
		if text == "" {
			var parts []string
			for _, p := range m.list("contentChunks") {
				if b := asObj(p); b.str("type") == "text" {
					parts = append(parts, b.str("text"))
				}
			}
			text = strings.Join(parts, "")
		}
		for _, x := range upTo(50, m.list("files")) {
			text += attached(asObj(x).str("name"))
		}
		c.Messages = append(c.Messages, Msg{r, text, m.time("createdAt", "created_at")})
	}
	slices.SortStableFunc(c.Messages, func(a, b Msg) int { return a.At.Compare(b.At) })
	return s.give(c)
}

// lmStudio reads one chat of LM Studio's conversations folder.
func (s *scan) lmStudio(f *File, raw []byte) error {
	o := toObj(raw)
	c := &Chat{Key: "lmstudio:" + strings.TrimSuffix(f.base(), ".conversation.json"), Source: LMStudio, Title: o.str("name"), Created: o.time("createdAt")}
	texts := func(l []any) string {
		var b strings.Builder
		for _, p := range l {
			if x := asObj(p); x.str("type") == "text" {
				b.WriteString(x.str("text"))
			}
		}
		return b.String()
	}
	for _, v := range o.list("messages") {
		m := asObj(v)
		vs := m.list("versions")
		n, _ := m["currentlySelected"].(float64)
		if !(n >= 0 && n < float64(len(vs))) { // also when it is no number, or too large for an int
			continue
		}
		ver := asObj(vs[int(n)])
		parts := []string{texts(ver.list("content"))}
		for _, st := range ver.list("steps") {
			b := asObj(st)
			if b.str("type") == "contentBlock" && b.obj("style").str("type") != "thinking" {
				parts = append(parts, texts(b.list("content")))
			}
		}
		if r := ver.str("role"); r == "user" || r == "assistant" {
			c.Messages = append(c.Messages, Msg{r, strings.Join(parts, ""), time.Time{}})
		}
	}
	for i := range c.Messages {
		c.Messages[i].At = c.Created
	}
	return s.give(c)
}

var geminiChat = regexp.MustCompile(`gemini\.google\.com/(?:u/\d+/)?(?:app|gem/[^/?#]+)/([0-9a-zA-Z_-]{6,})`)

// gemini reads Google Takeout's activity list: one record for each question, newest first. Newer exports link each record
// to its chat; the others are put together by day.
func (s *scan) gemini(f *File) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	byChat := map[string]*Chat{}
	var order []*Chat
	size := 0
	err = eachElem(rc, nil, func(_ string, raw json.RawMessage) error {
		if err := s.ctx.Err(); err != nil {
			return stopErr{err}
		}
		o := toObj(raw)
		title := o.str("title")
		if !strings.HasPrefix(o.str("header"), "Gemini") {
			return nil
		}
		q, ok := strings.CutPrefix(strings.ReplaceAll(title, "\u00a0", " "), "Prompted ")
		if !ok {
			if _, has := o["safeHtmlItem"]; !has { // "Created", "Gave feedback"; other languages have other words
				return nil
			}
			q = title
		}
		at := o.time("time")
		key, name := "day:"+at.Format("2006-01-02"), "Gemini, "+at.Format("January 2, 2006")
		if m := geminiChat.FindSubmatch(raw); m != nil {
			key, name = string(m[1]), ""
		}
		c := byChat[key]
		if c == nil {
			if len(byChat) == MaxChats {
				return nil
			}
			c = &Chat{Key: "gemini:" + key, Source: Gemini, Title: name}
			byChat[key] = c
			order = append(order, c)
		}
		var answer []string
		for _, h := range o.list("safeHtmlItem") {
			if t := asObj(h).str("html"); t != "" && s.opt.HTMLText != nil {
				answer = append(answer, s.opt.HTMLText(t))
			}
		}
		a := strings.Join(answer, "\n\n")
		if size += len(q) + len(a) + 200; size > 256<<20 { // records of one chat can be far apart, so this file is held whole
			return errTooBig
		}
		c.Messages = append(c.Messages, Msg{"assistant", a, at}, Msg{"user", q, at}) // turned round below
		return nil
	})
	for _, c := range order {
		slices.Reverse(c.Messages)
		slices.SortStableFunc(c.Messages, func(a, b Msg) int { return a.At.Compare(b.At) })
		if e := s.give(c); e != nil {
			return e
		}
	}
	return err
}

// copilot reads the CSV files of Microsoft's privacy dashboard. Rows of a chat stand together; the order of time is not
// certain, so it is set here.
func (s *scan) copilot(f *File) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	r := csv.NewReader(io.LimitReader(rc, maxElem))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	head, err := r.Read()
	if err != nil {
		return err
	}
	col := func(names ...string) int {
		for i, h := range head {
			if slices.Contains(names, strings.ToLower(strings.Trim(h, "\ufeff \""))) {
				return i
			}
		}
		return -1
	}
	name, at, who, text := col("conversation", "chatname"), col("time", "createdat"), col("author"), col("message", "messagecontent")
	if name < 0 || at < 0 || who < 0 || text < 0 {
		s.found.note("%s is left out: it holds no chats.", short(f.Path))
		return nil
	}
	var cur *Chat
	flush := func() error {
		if cur == nil {
			return nil
		}
		c := cur
		cur = nil
		slices.SortStableFunc(c.Messages, func(a, b Msg) int {
			if d := a.At.Compare(b.At); d != 0 || a.Role == b.Role {
				return d
			}
			return strings.Compare(b.Role, a.Role) // at the same second the question goes first
		})
		c.Key = fmt.Sprint("copilot:", c.Messages[0].At.Unix(), ":", oneLine(c.Title, 80))
		return s.give(c)
	}
	var bad error
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			bad = err
			break
		}
		if len(row) <= max(name, at, who, text) {
			continue
		}
		if cur == nil || cur.Title != row[name] {
			if err := flush(); err != nil {
				return err
			}
			cur = &Chat{Source: Copilot, Title: row[name]}
		}
		cur.Messages = append(cur.Messages, Msg{side(strings.TrimSpace(row[who])), row[text], asTime(row[at])})
	}
	if err := flush(); err != nil {
		return err
	}
	return bad
}
