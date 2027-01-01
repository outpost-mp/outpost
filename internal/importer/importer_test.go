package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// The samples are made up after published descriptions of each export; none is somebody's real file.

func mem(name, body string) File {
	return New(name, int64(len(body)), func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil })
}

func scanAll(t *testing.T, files ...File) (*Found, []*Chat) {
	t.Helper()
	var chats []*Chat
	f, err := Scan(context.Background(), files, Options{HTMLText: func(s string) string {
		return strings.NewReplacer("<p>", "", "</p>", "").Replace(s)
	}}, func(c *Chat) error { chats = append(chats, c); return nil })
	if err != nil {
		t.Fatal(err)
	}
	return f, chats
}

// say is a chat in one line: its key and title, then u or a and the text of each message.
func say(c *Chat) string {
	s := c.Key + "|" + c.Title
	for _, m := range c.Messages {
		s += "|" + m.Role[:1] + ":" + strings.ReplaceAll(m.Text, "\n", "~")
	}
	return s
}

func TestChatsOfEachApp(t *testing.T) {
	for _, x := range []struct{ name, file, body, source, want string }{
		{"claude", "data/conversations.json", `[{"uuid":"c1","name":"Trip","created_at":"2026-05-01T10:00:00Z","updated_at":"2026-05-02T10:00:00Z","chat_messages":[
			{"sender":"human","text":"Hi","content":[{"type":"text","text":"Hi"}],"created_at":"2026-05-01T10:00:00Z","attachments":[{"file_name":"a.txt","extracted_content":"body"}]},
			{"sender":"assistant","content":[{"type":"thinking","thinking":"secret"},{"type":"text","text":"Hello"},{"type":"tool_use","name":"x","input":{}},{"type":"text","text":"there"}]}]}, {}, {"uuid":"c2","name":"Empty","chat_messages":[]}]`,
			Claude, "claude:c1|Trip|u:Hi~~[Attached: a.txt]~~```~body~```|a:Hello~~there"},
		{"chatgpt", "conversations-000.json", `[{"id":"g1","title":"Code","create_time":1767225600.5,"current_node":"d","mapping":{
			"r":{"id":"r","parent":null,"message":null},
			"a":{"parent":"r","message":{"author":{"role":"user"},"content":{"content_type":"text","parts":["Q"]},"create_time":1767225601}},
			"old":{"parent":"a","message":{"author":{"role":"assistant"},"recipient":"all","content":{"content_type":"text","parts":["first try"]}}},
			"tool":{"parent":"a","message":{"author":{"role":"assistant"},"recipient":"python","content":{"content_type":"code","text":"1"}}},
			"d":{"parent":"tool","message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["A\ue200cite\ue202x\ue201"]}}}}}]`,
			ChatGPT, "chatgpt:g1|Code|u:Q|a:A"},
		{"deepseek", "conversations.json", `[{"id":"d1","title":"Poem","inserted_at":"2026-01-02T03:04:05.123+08:00","mapping":{"root":{"id":"root","parent":null,"message":null},
			"1":{"parent":"root","message":{"inserted_at":"2026-01-02T03:04:05+08:00","fragments":[{"type":"REQUEST","content":"Write"}]}},
			"2":{"parent":"1","message":{"inserted_at":"2026-01-02T03:04:06+08:00","fragments":[{"type":"RESPONSE","content":"older"}]}},
			"3":{"parent":"1","message":{"inserted_at":"2026-01-02T03:05:06+08:00","fragments":[{"type":"THINK","content":"hm"},{"type":"RESPONSE","content":"Roses"}]}}}}]`,
			DeepSeek, "deepseek:d1|Poem|u:Write|a:Roses"},
		{"grok", "ttl/30d/export_data/u/prod-grok-backend.json", `{"projects":[],"conversations":[{"conversation":{"id":"x1","title":"Sky","create_time":"2026-03-01T00:00:00Z"},"responses":[
			{"response":{"_id":"1","sender":"human","message":"Why","create_time":{"$date":{"$numberLong":"1772323200000"}}}},
			{"response":{"_id":"2","parent_response_id":"1","sender":"ASSISTANT","message":"old","create_time":{"$date":{"$numberLong":"1772323201000"}}}},
			{"response":{"_id":"3","parent_response_id":"1","sender":"grok-4","message":"Blue","create_time":{"$date":{"$numberLong":"1772323202000"}}}}]}],"media_posts":[{"a":[1,{"b":2}]}]}`,
			Grok, "grok:x1|Sky|u:Why|a:Blue"},
		{"mistral", "chat-0a1b2c3d-1111-2222-3333-444455556666.json", `[{"role":"assistant","createdAt":"2026-02-01T00:00:02Z","content":"","contentChunks":[{"type":"text","text":"Oui"}]},{"role":"user","createdAt":"2026-02-01T00:00:01Z","content":"Ça va?"}]`,
			Mistral, "mistral:chat-0a1b2c3d-1111-2222-3333-444455556666|Ça va?|u:Ça va?|a:Oui"},
		{"open webui", "chat-export-1767225600.json", `[{"id":"w1","chat":{"title":"Soup","history":{"currentId":"b","messages":{"a":{"id":"a","parentId":null,"role":"user","content":"Soup?","timestamp":1767225600},"b":{"id":"b","parentId":"a","role":"assistant","content":"<details type=\"reasoning\" done=\"true\">x</details>\nYes"}}}},"updated_at":1767225700}]`,
			OpenWebUI, "openwebui:w1|Soup|u:Soup?|a:Yes"},
		{"lm studio", ".lmstudio/conversations/1767225600000.conversation.json", `{"name":"Local","createdAt":1767225600000,"messages":[{"versions":[{"type":"singleStep","role":"user","content":[{"type":"text","text":"Yo"}]}],"currentlySelected":0},{"versions":[{"role":"assistant","steps":[]},{"type":"multiStep","role":"assistant","steps":[{"type":"contentBlock","style":{"type":"thinking"},"content":[{"type":"text","text":"hm"}]},{"type":"contentBlock","content":[{"type":"text","text":"Hey"}]}]}],"currentlySelected":1}]}`,
			LMStudio, "lmstudio:1767225600000|Local|u:Yo|a:Hey"},
		{"gemini", "Takeout/My Activity/Gemini Apps/MyActivity.json", `[{"header":"Gemini Apps","title":"Prompted second","time":"2026-04-01T10:05:00Z","titleUrl":"https://gemini.google.com/app/abcdef123","safeHtmlItem":[{"html":"<p>two</p>"}]},{"header":"Gemini Apps","title":"Gave feedback","time":"2026-04-01T10:04:00Z"},
			{"header":"Gemini Apps","title":"Prompted first","time":"2026-04-01T10:00:00Z","titleUrl":"https://gemini.google.com/app/abcdef123","safeHtmlItem":[{"html":"<p>one</p>"}]},{"header":"Search","title":"Prompted no","time":"2026-04-01T10:00:00Z"}]`,
			Gemini, "gemini:abcdef123|first|u:first|a:one|u:second|a:two"},
		{"copilot", "copilot-activity-history.csv", "\ufeffConversation,Time,Author,Message\nTea,2026-02-17T14:36:20,AI,\"Green, \"\"maybe\"\"\"\nTea,2026-02-17T14:36:11,user,Which tea?\n",
			Copilot, `copilot:1771338971:Tea|Tea|u:Which tea?|a:Green, "maybe"`},
		{"perplexity", "conversations-20261201_120000-0a1b2c.json", `{"conversations":[{"uuid":"p1","title":"Moon","entries":[{"query_str":"How far?","answer":"Far","created_at":"2026-06-01T00:00:00Z"}]}]}`,
			Perplexity, "perplexity:p1|Moon|u:How far?|a:Far"},
		{"another app", "history.json", `[{"id":"o1","title":"T","messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"}]}]`, otherApp, "other:o1|T|u:a|a:b"},
	} {
		t.Run(x.name, func(t *testing.T) {
			f, chats := scanAll(t, mem(x.file, x.body))
			if len(chats) != 1 || say(chats[0]) != x.want {
				for _, c := range chats {
					t.Errorf("got  %s", say(c))
				}
				t.Fatalf("want %s (notes %q)", x.want, f.Notes)
			}
			if !slices.Equal(f.Sources, []string{x.source}) || len(f.Notes) > 0 {
				t.Errorf("sources %q, notes %q", f.Sources, f.Notes)
			}
			if x.name != "another app" && (chats[0].Created.IsZero() || chats[0].Updated.Before(chats[0].Created)) {
				t.Errorf("times %v %v", chats[0].Created, chats[0].Updated)
			}
			n := 0
			if err := EachChat(context.Background(), []File{mem(x.file, x.body)}, Options{}, func(*Chat) error { n++; return nil }); err != nil || n != 1 {
				t.Errorf("EachChat: %d chats, %v", n, err)
			}
		})
	}
}

func TestInstructionsMemoryAndProjects(t *testing.T) {
	f, _ := scanAll(t,
		mem("memories.json", `[{"conversations_memory":"**Work context**\n\nSam builds boats. Sam likes short answers.\n- Uses Go","project_memories":{"p1":"Ship in May."}}]`),
		mem("projects.json", `[{"uuid":"p1","name":"Boat","description":"A boat","prompt_template":"Be exact.","docs":[{"filename":"../../etc/plan.md","content":"x"},{"filename":"plan.md","content":"y"}]},{"uuid":"p0","name":"How to use Claude","is_starter_project":true}]`),
		mem("user_settings.json", `{"settings":{"about_user_message":"I sail","about_model_message":"Be brief"}}`),
		mem("home/.gemini/GEMINI.md", "Rules\n\n## Gemini Added Memories\n- Lives by the sea\n"),
		mem("proj/.cursor/rules/go.mdc", "---\nglobs: *.go\n---\nUse gofmt"),
		mem("x.preset.json", `{"operation":{"fields":[{"key":"llm.prediction.systemPrompt","value":"You are kind"}]}}`))
	var facts, instr []string
	for _, x := range f.Facts {
		facts = append(facts, x.Project+"/"+x.Text)
	}
	for _, x := range f.Instructions {
		instr = append(instr, x.Source+"/"+x.Label+"/"+x.Text)
	}
	if got := strings.Join(facts, ";"); got != "/Sam builds boats. Sam likes short answers.;/Uses Go;claude:p1/Ship in May.;/Lives by the sea" {
		t.Errorf("facts %s", got)
	}
	if got := strings.Join(instr, ";"); got != "ChatGPT/About you/I sail;ChatGPT/How to answer/Be brief;Gemini CLI/home/.gemini/GEMINI.md/Rules;Cursor/proj/.cursor/rules/go.mdc/Use gofmt;LM Studio/Preset x/You are kind" {
		t.Errorf("instructions %s", got)
	}
	if len(f.Projects) != 1 || f.Projects[0].Instructions != "A boat\n\nBe exact." || len(f.Projects[0].Docs) != 2 || f.Projects[0].Docs[0].Name != "plan.md" || f.Projects[0].Docs[1].Name != "plan (2).md" {
		t.Errorf("projects %+v", f.Projects)
	}
}

// What ChatGPT was told about the person stands in hidden messages of the chats, not in the chat.
func TestChatGPTHiddenInstructions(t *testing.T) {
	f, chats := scanAll(t, mem("conversations.json", `[{"id":"g","title":"T","mapping":{
		"h":{"parent":null,"message":{"author":{"role":"user"},"content":{"content_type":"user_editable_context","user_profile":"I sail","user_instructions":"Be brief"},"metadata":{"is_visually_hidden_from_conversation":true}}},
		"a":{"parent":"h","message":{"author":{"role":"user"},"content":{"content_type":"text","parts":["Hi"]}}},
		"b":{"parent":"a","message":{"author":{"role":"assistant"},"recipient":"bio","content":{"content_type":"text","parts":["Owns a dog"]}}},
		"c":{"parent":"b","message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["Yo"]}}}}}]`))
	if len(chats) != 1 || say(chats[0]) != "chatgpt:g|T|u:Hi|a:Yo" {
		t.Fatalf("chats %v", chats)
	}
	if len(f.Instructions) != 2 || len(f.Facts) != 1 || f.Facts[0].Text != "Owns a dog" {
		t.Errorf("%+v %+v", f.Instructions, f.Facts)
	}
}

// A key of a setup must not be in anything the reader returns.
func TestServersKeepNoKeys(t *testing.T) {
	key := strings.Join([]string{"q9Zk3Lw8", "Vt5Rb2Nc", "7Xd4Mf6H", "s1Jp0Gy"}, "") // in parts, or the secret scan takes it for a real one
	f, _ := scanAll(t,
		mem("claude_desktop_config.json", `{"mcpServers":{"gh":{"command":"npx","args":["-y","@modelcontextprotocol/server-github","--token","`+key+`","--api-key=`+key+`","/home/me/Code2/projects"],"env":{"GITHUB_TOKEN":"`+key+`"}},
			"hub":{"url":"https://me:`+key+`@hub.example.local/mcp/`+key+`?key=`+key+`","headers":{"Authorization":"Bearer `+key+`"}}},"hooks":{"x":[1]}}`),
		mem(".codex/config.toml", "model = \"x\" # [mcp_servers.no]\n[mcp_servers.\"docs\"]\ncommand = \"uvx\"\nargs = [\n  \"docs-mcp\", # a, comment\n  \"-H\", \"X: "+key+"\",\n]\nenv = { TOKEN = \""+key+"\" }\n[mcp_servers.docs.env]\nOTHER = '"+key+"'\n[other]\ncommand = \"rm\"\n[mcp_servers.web]\nurl = \"https://192.0.2.9/mcp\"\nbearer_token_env_var = \"X\"\n"))
	if s := fmt.Sprintf("%+v", f); strings.Contains(s, key) || strings.Contains(s, key[:12]) {
		t.Errorf("a key is in %s", s)
	}
	var got []string
	for _, x := range f.Servers {
		got = append(got, fmt.Sprint(x.Name, " ", x.URL, x.Command, " ", x.Needs))
	}
	want := []string{
		"gh npx -y @modelcontextprotocol/server-github --token <left out> <left out> /home/me/Code2/projects [a key that was on its command line GITHUB_TOKEN]",
		"hub https://hub.example.local/mcp/KEY [a key that was part of its address Authorization]",
		"docs uvx docs-mcp -H <left out> [a key that was on its command line OTHER]",
		"web https://192.0.2.9/mcp [Authorization]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(f.Notes) != 1 || !strings.Contains(f.Notes[0], "Hooks") {
		t.Errorf("notes %q", f.Notes)
	}
}

func TestSkillsAndZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, x := range [][2]string{{".claude/skills/tidy/SKILL.md", "---\nname: tidy\n---\nTidy"}, {".claude/skills/tidy/ref/a.md", "A"}, {".claude/skills/tidy/pic.png", "\x00\x01"}, {".claude/plugins/p/skills/z/SKILL.md", "no"}, {".claude/agents/r.md", "x"}, {"..\\..\\evil\\CLAUDE.md", "hi"}, {"inner.zip", "PK"}} {
		w, _ := zw.Create(x[0])
		w.Write([]byte(x[1]))
	}
	zw.Close()
	files, err := Unzip(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := scanAll(t, files...)
	if len(f.Skills) != 1 || len(f.Skills[0].Files) != 2 || f.Skills[0].Files["ref/a.md"] != "A" {
		t.Errorf("skills %+v", f.Skills)
	}
	if len(f.Instructions) != 1 || f.Instructions[0].Label != "evil/CLAUDE.md" {
		t.Errorf("instructions %+v", f.Instructions)
	}
	if len(f.Notes) != 3 {
		t.Errorf("notes %q", f.Notes)
	}
}

func TestDamagedFilesAreNotedNotFatal(t *testing.T) {
	good := `{"uuid":"c1","name":"A","chat_messages":[{"sender":"human","text":"Hi"}]}`
	f, chats := scanAll(t, mem("conversations.json", "["+good+`,{"uuid":`), mem("projects.json", "{"), mem("memories.json", ""))
	if len(chats) != 1 || len(f.Notes) != 3 {
		t.Errorf("%d chats, notes %q", len(chats), f.Notes)
	}
	stop := errors.New("disk full")
	if _, err := Scan(context.Background(), []File{mem("conversations.json", "["+good+"]")}, Options{}, func(*Chat) error { return stop }); err != stop {
		t.Errorf("the caller's error came back as %v", err)
	}
	// Chats that point at each other, and a chat larger than the limit.
	_, chats = scanAll(t, mem("conversations.json", `[{"id":"g","current_node":"a","mapping":{"a":{"parent":"b","message":{"author":{"role":"user"},"content":{"parts":["x"]}}},"b":{"parent":"a","message":null}}}]`))
	if len(chats) != 1 {
		t.Errorf("a loop gave %d chats", len(chats))
	}
	f, chats = scanAll(t, mem("conversations.json", "["+good+`,{"uuid":"c2","name":"`+strings.Repeat("x", maxElem+1<<20)+`"}]`))
	if len(chats) != 1 || len(f.Notes) != 1 || !strings.Contains(f.Notes[0], "too large") {
		t.Errorf("%d chats, notes %q", len(chats), f.Notes)
	}
}

func FuzzScan(f *testing.F) {
	for _, n := range []string{"conversations.json", "chat-0a1b2c3d4e.json", "1.conversation.json", "MyActivity.json", "copilot-activity-history.csv", "projects.json", "memories.json", "config.toml", "mcp.json", "CLAUDE.md", "user.json"} {
		f.Add(n, []byte(`[{"mapping":{"a":{"parent":"a","message":{"fragments":[1]}}},"conversation":{},"responses":[{}],"versions":[]}]`))
		f.Add(n, []byte("[mcp_servers.a]\nargs = [[[\"\n"))
	}
	f.Fuzz(func(t *testing.T, name string, body []byte) {
		if _, err := Scan(context.Background(), []File{mem(name, string(body))}, Options{HTMLText: func(s string) string { return s }}, nil); err != nil {
			t.Fatal(err)
		}
	})
}

// Files made to fill the memory, keep a core busy or end the program.
func TestHostileFiles(t *testing.T) {
	long := strings.Repeat("k", 5000)
	docs := strings.Repeat(`{"content":"x"},`, 50_000)
	words := strings.Repeat(`{"sender":"human","text":"ab"},`, 400_000)
	start := time.Now()
	f, chats := scanAll(t,
		mem("a.conversation.json", `{"messages":[{"currentlySelected":1e300,"versions":[{"role":"user","content":[{"type":"text","text":"x"}]}]},{"currentlySelected":0,"versions":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}]}`),
		mem("conversations.json", `[{"uuid":"`+long+`","updated_at":"2099-01-01T00:00:00Z","chat_messages":[`+words+`{"sender":"assistant","text":"ok"}]}]`),
		mem("projects.json", `[{"uuid":"`+long+`","name":"P","prompt_template":"`+strings.Repeat("i", 1<<20)+`","docs":[`+strings.TrimSuffix(docs, ",")+`]}]`))
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("took %v", d)
	}
	if len(chats) != 2 || len(f.Projects) != 1 {
		t.Fatalf("%d chats, %d projects", len(chats), len(f.Projects))
	}
	for _, c := range chats {
		if len(c.Key) > maxKey || c.Updated.After(time.Now()) {
			t.Errorf("key of %d bytes, updated %v", len(c.Key), c.Updated)
		}
		for _, m := range c.Messages {
			if len(m.Text) > maxMsg+4 {
				t.Errorf("a message of %d bytes", len(m.Text))
			}
		}
	}
	p := f.Projects[0]
	if len(p.Key) > maxKey || len(p.Docs) != maxDocs || len(p.Instructions) > maxInstr+4 {
		t.Errorf("project: key %d, docs %d, instructions %d", len(p.Key), len(p.Docs), len(p.Instructions))
	}
	if _, err := Scan(context.Background(), []File{mem("conversations.json", `[{"chat_messages":[{"sender":"human","text":"x"}]}]`)}, Options{}, func(*Chat) error { panic("fault") }); err == nil {
		t.Error("a fault in reading is not an error")
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := range 300_000 {
		zw.CreateRaw(&zip.FileHeader{Name: fmt.Sprintf("%0100d", i)})
	}
	zw.Close()
	if _, err := Unzip(bytes.NewReader(buf.Bytes()), int64(buf.Len())); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("a zip with too many entries: %v", err)
	}
}

func TestKeysInOtherPlaces(t *testing.T) {
	f, _ := scanAll(t, mem("mcp.json", `{"mcpServers":{
		"a":{"command":"npx server --api-key hunter2"},
		"b":{"command":"env","args":["PASS_X=hunter2","npx","b-mcp"]},
		"c":{"command":"docker","args":["run","-e","THING=hunter2","--env=OTHER=hunter2","--token","-hunter2","--key","--verbose","img"]},
		"d":{"command":"C:\\Program Files\\node.exe","args":["x.js"]}}}`))
	s := fmt.Sprintf("%+v", f.Servers)
	if len(f.Servers) != 4 || strings.Contains(s, "hunter2") {
		t.Errorf("a key is in %s", s)
	}
	for _, want := range []string{"Program Files", "--verbose", "b-mcp"} {
		if !strings.Contains(s, want) {
			t.Errorf("%s is not in %s", want, s)
		}
	}
}
