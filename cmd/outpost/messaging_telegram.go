package main

// Telegram's Bot API (https://core.telegram.org/bots/api): plain HTTPS requests from the controller, long polling for
// what comes in. Requests go through http.DefaultTransport, so local-only mode (internal/netguard) refuses them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	tgPoll     = 50 // seconds one request waits for messages
	tgMaxReply = 16 << 20
)

var tgTokenRe = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,100}$`)

// tgClient ends no redirect: the token is in the address.
var tgClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type telegram struct {
	base  string
	token string
	forms []string // of the token, for hideSecrets
}

func newTelegram(token string) *telegram {
	base := "https://api.telegram.org"
	if u := os.Getenv("OUTPOST_TELEGRAM_URL"); u != "" { // tests: a stand-in server
		base = strings.TrimRight(u, "/")
	}
	return &telegram{base: base, token: token, forms: secretForms(token)}
}

// tgError is a refusal by Telegram.
type tgError struct {
	Code  int
	Text  string
	After int  // seconds to wait, with 429
	Said  bool // Telegram's own words, not a proxy's page
}

func (e *tgError) Error() string {
	switch e.Code {
	case 401, 404: // 404: the address, so the token, is malformed
		return "Telegram does not accept this bot token: copy it again from @BotFather"
	case 409:
		return "another program is using this bot: stop it there, or make a new bot for Outpost"
	case 403:
		return "Telegram does not let the bot write to this person: they stopped the bot or deleted the chat"
	case 429:
		return "Telegram asks the bot to slow down: it tries again by itself"
	}
	return "Telegram refused the request: " + firstNonEmpty(e.Text, httpSays(e.Code))
}

// Is tells msgSend and the alerts what to do about it.
func (e *tgError) Is(target error) bool {
	return target == errMsgBlocked && e.Code == 403 && e.Said || target == errMsgSlow && e.Code == 429
}

// tgReply is what every request answers.
type tgReply struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Code   int             `json:"error_code"`
	Desc   string          `json:"description"`
	Params struct {
		After int `json:"retry_after"`
	} `json:"parameters"`
}

// do sends one request. now is Telegram's clock.
func (t *telegram) do(ctx context.Context, method, ctype string, body io.Reader, out any) (now time.Time, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", t.base+"/bot"+t.token+"/"+method, body)
	if err != nil {
		return now, errors.New("the bot token cannot be used in an address: copy it again from @BotFather")
	}
	req.Header.Set("Content-Type", ctype)
	resp, err := tgClient.Do(req)
	if err != nil {
		return now, hideSecretsErr(hideAddr(err), t.forms)
	}
	defer resp.Body.Close()
	if now, err = http.ParseTime(resp.Header.Get("Date")); err != nil {
		now = time.Now()
	}
	var a tgReply
	b, err := io.ReadAll(io.LimitReader(resp.Body, tgMaxReply))
	if err != nil {
		return now, hideSecretsErr(hideAddr(err), t.forms)
	}
	if json.Unmarshal(b, &a) != nil || !a.OK {
		code := a.Code
		if code == 0 {
			code = resp.StatusCode
		}
		return now, &tgError{Code: code, Text: hideSecrets(clipRunes(a.Desc, 300), t.forms), After: a.Params.After, Said: a.Code != 0}
	}
	if out != nil {
		if err := json.Unmarshal(a.Result, out); err != nil {
			return now, errors.New("Telegram's answer could not be read: Outpost may need an update")
		}
	}
	return now, nil
}

// call is do with a JSON body and a time limit; it waits once when Telegram asks for a short pause.
func (t *telegram) call(ctx context.Context, method string, body, out any) error {
	b, _ := json.Marshal(body)
	for try := 0; ; try++ {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, err := t.do(c, method, "application/json", bytes.NewReader(b), out)
		cancel()
		var te *tgError
		if try > 0 || !errors.As(err, &te) || te.Code != 429 || te.After > 30 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(max(te.After, 1)) * time.Second):
		}
	}
}

// msgWhoAmI checks a token and names its bot. For a new bot it also drops what people sent it before.
func msgWhoAmI(ctx context.Context, app, token string) (id, name string, err error) {
	if !tgTokenRe.MatchString(token) {
		return "", "", errors.New("this does not look like a bot token: copy the whole line @BotFather gave you, like 123456789:AA…")
	}
	t := newTelegram(token)
	var me struct {
		ID   int64  `json:"id"`
		Name string `json:"username"`
	}
	if err := t.call(ctx, "getMe", map[string]any{}, &me); err != nil {
		return "", "", err
	}
	if err := t.call(ctx, "deleteWebhook", map[string]any{"drop_pending_updates": true}, nil); err != nil {
		return "", "", err
	}
	var cmds []map[string]string
	for _, k := range msgCommands {
		cmds = append(cmds, map[string]string{"command": k[0], "description": k[1]})
	}
	_ = t.call(ctx, "setMyCommands", map[string]any{"commands": cmds}, nil) // only the menu in the app
	return strconv.FormatInt(me.ID, 10), me.Name, nil
}

type tgUser struct {
	ID    int64  `json:"id"`
	Bot   bool   `json:"is_bot"`
	First string `json:"first_name"`
	Last  string `json:"last_name"`
	Name  string `json:"username"`
}

type tgMessage struct {
	ID   int64  `json:"message_id"`
	From tgUser `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Date  int64  `json:"date"`
	Text  string `json:"text"`
	Reply *struct {
		ID   int64  `json:"message_id"`
		Text string `json:"text"`
	} `json:"reply_to_message"`
}

type tgUpdate struct {
	ID       int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
	Callback *struct {
		ID      string     `json:"id"`
		From    tgUser     `json:"from"`
		Message *tgMessage `json:"message"`
		Data    string     `json:"data"`
	} `json:"callback_query"`
}

// in is the update as every app has it.
func (u *tgUpdate) in(now time.Time) msgIn {
	in := msgIn{Seq: u.ID}
	var from tgUser
	var m *tgMessage
	switch {
	case u.Callback != nil:
		from, m = u.Callback.From, u.Callback.Message
		in.Button, in.Ack = u.Callback.Data, u.Callback.ID
		if in.Button == "" {
			return in
		}
	case u.Message != nil:
		m = u.Message
		from = m.From
		in.Text, in.Other = m.Text, m.Text == ""
		in.Age = now.Sub(time.Unix(m.Date, 0))
	}
	if m == nil {
		return in
	}
	in.Ext, in.To, in.Msg = strconv.FormatInt(from.ID, 10), strconv.FormatInt(m.Chat.ID, 10), strconv.FormatInt(m.ID, 10)
	in.Name, in.Handle = strings.TrimSpace(from.First+" "+from.Last), from.Name
	in.Direct = m.Chat.Type == "private" && from.ID != 0 && from.ID == m.Chat.ID && !from.Bot
	if m.Reply != nil {
		in.ReplyTo, in.ReplyText = strconv.FormatInt(m.Reply.ID, 10), clipRunes(m.Reply.Text, 40)
	}
	return in
}

func (t *telegram) run(ctx context.Context, from int64, up func(), got func(msgIn)) error {
	// The first request does not wait: what it brings came while the bot was not connected. A message says when it was
	// sent, a pressed button does not.
	poll, other, last := 0, 0, time.Now()
	for {
		if time.Since(last) > msgNumbersLast {
			from, last = 0, time.Now()
		}
		b, _ := json.Marshal(map[string]any{"offset": from, "timeout": poll, "allowed_updates": []string{"message", "callback_query"}})
		c, cancel := context.WithTimeout(ctx, (tgPoll+20)*time.Second)
		var list []tgUpdate
		now, err := t.do(c, "getUpdates", "application/json", bytes.NewReader(b), &list)
		cancel()
		var te *tgError
		if errors.As(err, &te) && te.Code == 409 && other < 3 { // often this program's own last request, ending
			other++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(3 * time.Second):
			}
			continue
		}
		if err != nil {
			return err
		}
		up()
		missed := poll == 0
		poll, other = tgPoll, 0
		for i := range list {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			from, last = list[i].ID+1, time.Now()
			in := list[i].in(now)
			in.Missed = missed
			got(in)
		}
	}
}

func tgRows(rows [][]msgBtn, urls bool) any {
	out := [][]map[string]string{}
	for _, row := range rows {
		var r []map[string]string
		for _, b := range row {
			switch {
			case b.URL == "":
				r = append(r, map[string]string{"text": firstNonEmpty(strings.TrimSpace(b.Label), "…"), "callback_data": b.Data})
			case urls:
				r = append(r, map[string]string{"text": b.Label, "url": b.URL})
			}
		}
		if len(r) > 0 {
			out = append(out, r)
		}
	}
	return map[string]any{"inline_keyboard": out}
}

func (t *telegram) send(ctx context.Context, to string, m msgOut) (string, error) {
	text := html.EscapeString(m.Text)
	if m.MD {
		text = tgHTML(m.Text)
	}
	if m.Title != "" {
		text = strings.TrimSpace("<b>" + html.EscapeString(m.Title) + "</b>\n" + text)
	}
	body := map[string]any{"chat_id": to, "text": text, "parse_mode": "HTML", "link_preview_options": map[string]bool{"is_disabled": true}}
	if len(m.Rows) > 0 {
		body["reply_markup"] = tgRows(m.Rows, true)
	}
	var sent struct {
		ID int64 `json:"message_id"`
	}
	err := t.call(ctx, "sendMessage", body, &sent)
	var te *tgError
	if errors.As(err, &te) && te.Code == 400 { // formatting or a link button it does not take: the plain text still arrives
		delete(body, "parse_mode")
		body["text"] = strings.TrimSpace(m.Title + "\n" + m.Text)
		if len(m.Rows) > 0 {
			body["reply_markup"] = tgRows(m.Rows, false)
		}
		err = t.call(ctx, "sendMessage", body, &sent)
	}
	return strconv.FormatInt(sent.ID, 10), err
}

func (t *telegram) setButtons(ctx context.Context, to, id string, rows [][]msgBtn) error {
	n, _ := strconv.ParseInt(id, 10, 64)
	return t.call(ctx, "editMessageReplyMarkup", map[string]any{"chat_id": to, "message_id": n, "reply_markup": tgRows(rows, true)}, nil)
}

func (t *telegram) ack(ctx context.Context, in msgIn) {
	_ = t.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": in.Ack}, nil)
}

func (t *telegram) typing(ctx context.Context, to string) {
	_ = t.call(ctx, "sendChatAction", map[string]any{"chat_id": to, "action": "typing"}, nil)
}

func (t *telegram) maxText() int   { return 4096 }
func (t *telegram) maxFile() int64 { return 50_000_000 }

func (t *telegram) sendFile(ctx context.Context, to, name string, r io.Reader) error {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		err := mw.WriteField("chat_id", to)
		if err == nil {
			var fw io.Writer
			if fw, err = mw.CreateFormFile("document", name); err == nil {
				_, err = io.Copy(fw, r)
			}
		}
		if err == nil {
			err = mw.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	_, err := t.do(ctx, "sendDocument", mw.FormDataContentType(), pr, nil)
	_ = pr.Close() // ends the writer when the request ended early
	return err
}

var (
	tgCodeRe = regexp.MustCompile("`([^`\n]+)`")
	tgBoldRe = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	tgHeadRe = regexp.MustCompile(`^#{1,6}\s+(.+)$`)
	tgLinkRe = regexp.MustCompile(`!?\[([^\]\n]*)\]\(([^)\s]+)\)`)
)

// tgHTML turns the Markdown a model writes into the few tags Telegram knows. Everything is escaped first, and a link
// shows its address, so no answer can hide where one leads.
func tgHTML(md string) string {
	var out []string
	code := false
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			if code = !code; code {
				out = append(out, "<pre>")
			} else {
				out = append(out, "</pre>")
			}
			continue
		}
		esc := html.EscapeString(line)
		if code {
			out = append(out, esc)
			continue
		}
		if h := tgHeadRe.FindStringSubmatch(esc); h != nil {
			out = append(out, "<b>"+strings.ReplaceAll(h[1], "**", "")+"</b>")
			continue
		}
		var b strings.Builder
		at := 0
		plain := func(s string) string {
			return tgBoldRe.ReplaceAllString(tgLinkRe.ReplaceAllString(s, "$1 ($2)"), "<b>$1</b>")
		}
		for _, m := range tgCodeRe.FindAllStringSubmatchIndex(esc, -1) {
			fmt.Fprintf(&b, "%s<code>%s</code>", plain(esc[at:m[0]]), esc[m[2]:m[3]])
			at = m[1]
		}
		b.WriteString(plain(esc[at:]))
		out = append(out, b.String())
	}
	if code {
		out = append(out, "</pre>")
	}
	s := strings.Join(out, "\n")
	s = strings.ReplaceAll(s, "<pre>\n", "<pre>")
	return strings.ReplaceAll(s, "\n</pre>", "</pre>")
}
