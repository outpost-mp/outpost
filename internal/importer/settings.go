package importer

import (
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// knownSetting says whether a JSON file's name is one that settings reads, so it is not tried as a list of chats.
func knownSetting(b string) bool {
	switch strings.ToLower(b) {
	case "projects.json", "memories.json", "users.json", "user.json", "user_settings.json", "custom_instructions.json", "claude_desktop_config.json", ".claude.json",
		"mcp.json", ".mcp.json", "mcp_config.json", "settings.json", "settings.local.json", "export_manifest.json", "manifest.json", "package.json":
		return true
	}
	return strings.HasSuffix(b, ".preset.json")
}

var (
	projectFile = regexp.MustCompile(`(?i)(^|/)projects/[0-9a-f-]{8,}\.json$`)
	memoryFile  = regexp.MustCompile(`(?i)(^|/)(memories\.json|memories/[^/]+\.json|memories[-_ (][^/]*\.json)$`)
	rulesFile   = regexp.MustCompile(`(?i)(^|/)\.?(claude|cursor)/rules/.+\.(md|mdc)$`)
)

// settings reads what is not a chat: instructions, memory, projects and MCP setups.
func (s *scan) settings(f *File) {
	b := f.base()
	low := strings.ToLower(b)
	var err error
	switch {
	case memoryFile.MatchString(f.Path):
		err = s.json(f, func(v any) { s.memories(v) })
	case low == "projects.json":
		err = s.json(f, func(v any) {
			for _, p := range asList(v) {
				s.claudeProject(asObj(p))
			}
		})
	case projectFile.MatchString(f.Path):
		err = s.json(f, func(v any) { s.claudeProject(asObj(v)) })
	case low == "user.json" || low == "user_settings.json" || low == "custom_instructions.json":
		err = s.json(f, func(v any) { s.chatGPTSettings(asObj(v), 0) })
	case low == "claude_desktop_config.json":
		err = s.servers(f, Claude)
	case low == ".claude.json":
		err = s.servers(f, ClaudeCode)
	case low == "settings.json" || low == "settings.local.json":
		err = s.servers(f, toolOf(f.Path))
	case low == "mcp.json" || low == ".mcp.json" || low == "mcp_config.json":
		err = s.servers(f, toolOf(f.Path))
	case low == "config.toml":
		var t string
		if t, err = f.readText(maxSmall); err == nil {
			for _, x := range tomlServers(t) {
				s.server(Codex, f, x.name, x.o)
			}
			if in := tomlTop(t, "developer_instructions"); in != "" {
				s.instructions(Codex, "Developer instructions", in)
			}
		}
	case strings.HasSuffix(low, ".preset.json"):
		err = s.json(f, func(v any) {
			for _, x := range asObj(v).obj("operation").list("fields") {
				if o := asObj(x); o.str("key") == "llm.prediction.systemPrompt" {
					s.instructions(LMStudio, "Preset "+oneLine(strings.TrimSuffix(b, ".preset.json"), 60), o.str("value"))
				}
			}
		})
	case low == "claude.md" || low == "agents.md" || low == "agents.override.md" || low == "gemini.md" || low == ".cursorrules" || rulesFile.MatchString(f.Path) || strings.HasSuffix(low, ".mdc"):
		var t string
		if t, err = f.readText(maxSmall); err == nil {
			s.rules(f, low, t)
		}
	}
	if err != nil {
		s.found.note("%s is left out: it is damaged, too large or not text.", short(f.Path))
	}
}

func (s *scan) json(f *File, fn func(any)) error {
	b, err := f.readSmall(maxElem)
	if err != nil {
		return err
	}
	if crowded(b) {
		return errTooBig
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	fn(v)
	return nil
}

// toolOf names the tool a settings file belongs to by its folder.
func toolOf(p string) string {
	p = "/" + strings.ToLower(p)
	for _, x := range []struct{ dir, name string }{{"claude", ClaudeCode}, {"codex", Codex}, {"agents", Codex}, {"gemini", GeminiCLI}, {"cursor", Cursor}, {"lmstudio", LMStudio}, {"lm-studio", LMStudio}, {"vscode", "VS Code"}, {"windsurf", "Windsurf"}} {
		if strings.Contains(p, "/."+x.dir+"/") || strings.Contains(p, "/"+x.dir+"/") {
			return x.name
		}
	}
	return otherApp
}

// rules takes an instructions file of a coding tool. Front matter is about when that tool reads it, so it goes.
func (s *scan) rules(f *File, low, t string) {
	src := toolOf(f.Path)
	if src == otherApp {
		switch {
		case low == "claude.md":
			src = ClaudeCode
		case strings.HasPrefix(low, "agents"):
			src = Codex
		case low == "gemini.md":
			src = GeminiCLI
		default:
			src = Cursor
		}
	}
	if rest, ok := strings.CutPrefix(t, "---\n"); ok {
		if _, body, ok := strings.Cut(rest, "\n---"); ok {
			t = strings.TrimLeft(body, "-")
		}
	}
	if at := strings.Index(t, "## Gemini Added Memories"); at >= 0 {
		mem := t[at+len("## Gemini Added Memories"):]
		after := ""
		if end := strings.Index(mem, "\n#"); end >= 0 {
			mem, after = mem[:end], mem[end:]
		}
		s.facts(GeminiCLI, "", mem)
		t = t[:at] + after
	}
	label := f.Path
	if !strings.Contains(label, "/") {
		label = f.base()
	}
	s.instructions(src, oneLine(label, 100), t)
}

// memories reads what Claude keeps (texts under conversations_memory and project_memories), and lists of facts.
func (s *scan) memories(v any) {
	if o := asObj(v); o != nil && !o.has("conversations_memory") && !o.has("project_memories") {
		for _, k := range []string{"memories", "facts", "data"} {
			if l := o.list(k); l != nil {
				v = l
				break
			}
		}
	}
	l := asList(v)
	if l == nil {
		l = []any{v}
	}
	src := otherApp
	for _, x := range l {
		if t, ok := x.(string); ok {
			s.facts(src, "", t)
			continue
		}
		o := asObj(x)
		if o.has("conversations_memory") || o.has("project_memories") {
			s.facts(Claude, "", o.str("conversations_memory"))
			pm := o.obj("project_memories")
			for _, id := range sortedKeys(pm) {
				t, _ := pm[id].(string)
				if t == "" {
					t = asObj(pm[id]).str("content", "memory", "text")
				}
				s.facts(Claude, "claude:"+id, t)
			}
			continue
		}
		s.facts(src, "", o.str("content", "memory", "text", "fact", "value"))
	}
}

func (s *scan) claudeProject(o obj) {
	id := o.str("uuid", "id")
	if id == "" || o.yes("is_starter_project") { // the sample every account has
		return
	}
	p := Project{Key: "claude:" + id, Source: Claude, Name: o.str("name"), Instructions: o.str("prompt_template")}
	if d := strings.TrimSpace(o.str("description")); d != "" {
		p.Instructions = strings.TrimSpace(d + "\n\n" + p.Instructions)
	}
	taken := map[string]bool{}
	for _, x := range upTo(maxDocs+1, o.list("docs")) { // the one more makes project say that some are left out
		d := asObj(x)
		name := path.Base(cleanPath(d.str("filename", "name")))
		if name == "." || name == "/" || name == "" {
			name = "document.txt"
		}
		if path.Ext(name) == "" {
			name += ".txt"
		}
		if ext := path.Ext(name); len(name) > 120 {
			name = clip(strings.TrimSuffix(name, ext), 90) + clip(ext, 20)
		}
		for i := 2; taken[strings.ToLower(name)]; i++ {
			name = uniqueName(name, i)
		}
		taken[strings.ToLower(name)] = true
		p.Docs = append(p.Docs, Doc{name, d.str("content")})
	}
	s.project(p)
}

var numbered = regexp.MustCompile(` \(\d+\)$`)

func uniqueName(name string, n int) string {
	ext := path.Ext(name)
	stem := numbered.ReplaceAllString(strings.TrimSuffix(name, ext), "")
	return stem + " (" + itoa(n) + ")" + ext
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// looseProject reads a project whose fields are not known for certain.
func (s *scan) looseProject(source string, o obj) {
	if in := o.obj("project"); in != nil {
		o = in
	}
	id, name := o.str("id", "_id", "project_id", "workspace_id", "uuid"), o.str("name", "title")
	if id == "" {
		return
	}
	s.project(Project{Key: strings.ToLower(source) + ":" + id, Source: source, Name: name, Instructions: o.str("custom_personality", "instructions", "custom_instructions", "system_prompt")})
}

// chatGPTSettings looks for the custom instructions, which have had several names and places.
func (s *scan) chatGPTSettings(o obj, depth int) {
	if o == nil || depth > 4 {
		return
	}
	s.chatGPTInstructions(o.str("about_user_message", "about_user"), o.str("about_model_message", "about_model"))
	for _, k := range sortedKeys(o) {
		s.chatGPTSettings(asObj(o[k]), depth+1)
	}
}

// servers reads MCP setups out of a JSON settings file.
func (s *scan) servers(f *File, source string) error {
	return s.json(f, func(v any) {
		o := asObj(v)
		for _, k := range []string{"mcpServers", "servers"} {
			for _, name := range sortedKeys(o.obj(k)) {
				s.server(source, f, name, asObj(o.obj(k)[name]))
			}
		}
		if in := o.obj("mcp").obj("servers"); in != nil {
			for _, name := range sortedKeys(in) {
				s.server(source, f, name, asObj(in[name]))
			}
		}
		projects := o.obj("projects") // .claude.json keeps servers for single folders as well
		for _, dir := range sortedKeys(projects) {
			in := asObj(projects[dir]).obj("mcpServers")
			for _, name := range sortedKeys(in) {
				s.server(source, f, name, asObj(in[name]))
			}
		}
		if len(o.obj("hooks")) > 0 || len(o.obj("permissions")) > 0 {
			s.found.note("Hooks and permission rules in %s are left out: they run commands, or allow them, in that app only.", short(f.Path))
		}
	})
}

func (s *scan) server(source string, f *File, name string, o obj) {
	x := Server{Name: oneLine(name, 60), From: short(f.Path)}
	if x.Name == "" || o == nil {
		return
	}
	need := func(m obj) {
		for _, k := range sortedKeys(m) {
			if k = oneLine(k, 80); len(x.Needs) < 32 && !slices.Contains(x.Needs, k) {
				x.Needs = append(x.Needs, k)
			}
		}
	}
	if u := o.str("url", "serverUrl", "httpUrl"); u != "" {
		clean, hidden := bareURL(u)
		if clean == "" {
			return
		}
		x.URL = clean
		if hidden {
			x.Needs = append(x.Needs, "a key that was part of its address")
		}
		need(o.obj("headers"))
		need(o.obj("http_headers"))
		need(o.obj("env_http_headers"))
		if o.str("bearer_token_env_var") != "" {
			need(obj{"Authorization": true})
		}
	} else if cmd := o.str("command"); cmd != "" {
		leave := func() {
			if !slices.Contains(x.Needs, "a key that was on its command line") {
				x.Needs = append(x.Needs, "a key that was on its command line")
			}
		}
		// Some setups have the whole command line here. With a key in it, none of it is shown.
		prev := ""
		for _, t := range strings.Fields(cmd) {
			if secretWord(t) || secretOption.MatchString(prev) || setsEnv.MatchString(t) {
				cmd = "<left out>"
				leave()
				break
			}
			prev = t
		}
		words, plain := []string{word(cmd)}, []string{cmd}
		for i, a := range o.list("args") {
			t, _ := a.(string)
			if i == 32 {
				break
			}
			if secretWord(t) || setsEnv.MatchString(t) || i > 0 && secretOption.MatchString(asText(o.list("args")[i-1])) && !plainOption.MatchString(t) {
				words, plain = append(words, "<left out>"), append(plain, "<left out>")
				leave()
				continue
			}
			words, plain = append(words, word(t)), append(plain, t)
		}
		x.Command = clip(strings.Join(words, " "), 1000)
		need(o.obj("env"))
		x.Setup = setupText(x.Name, plain, o.obj("env"))
	} else {
		return
	}
	if slices.ContainsFunc(s.found.Servers, func(y Server) bool {
		return strings.EqualFold(y.Name, x.Name) && y.URL == x.URL && y.Command == x.Command
	}) {
		return
	}
	if len(s.found.Servers) == maxServers {
		s.found.note("Only the first %d connectors are read.", maxServers)
		return
	}
	s.found.source(source)
	s.found.Servers = append(s.found.Servers, x)
}

// setupText is the program's setup as a README has it, with a stand-in for each key, for the form that adds it here.
func setupText(name string, words []string, env obj) string {
	keys := map[string]string{}
	for _, k := range sortedKeys(env) {
		keys[k] = "<your " + k + ">"
	}
	b, err := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{name: struct {
		Command string            `json:"command"`
		Args    []string          `json:"args,omitempty"`
		Env     map[string]string `json:"env,omitempty"`
	}{words[0], words[1:], keys}}}, "", "  ")
	if err != nil || len(b) > 16<<10 { // as much as that form takes
		return ""
	}
	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(b))
}

func asText(v any) string { t, _ := v.(string); return t }

// bareURL is an address without what may be a key: the name and password in it, and its query.
func bareURL(s string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	hidden := u.User != nil || u.RawQuery != "" || u.Fragment != ""
	u.User, u.RawQuery, u.Fragment, u.ForceQuery = nil, "", "", false
	parts := strings.Split(u.Path, "/")
	for i, p := range parts {
		if secretWord(p) {
			parts[i], hidden = "KEY", true
		}
	}
	u.Path, u.RawPath = strings.Join(parts, "/"), ""
	return clip(u.String(), 500), hidden
}

var (
	secretOption = regexp.MustCompile(`(?i)^(--?[a-z0-9_-]*(token|secret|passw(or)?d|key|credentials?|auth|header)|-H)$`)
	setsEnv      = regexp.MustCompile(`^(-e|--env)?=?[A-Z][A-Z0-9_]*=.`) // KEY=value, as for docker or env
	plainOption  = regexp.MustCompile(`^--[a-z][a-z-]*$`)
	secretValue  = regexp.MustCompile(`(?i)(token|secret|passw(or)?d|api[-_]?key|access[-_]?key|credentials?|authorization|bearer|auth)[a-z0-9_-]*\s*[=: ]\s*\S|://[^/@\s]*@|[?&][^=\s]+=`)
	knownKey     = regexp.MustCompile(`(?i)(^|[^a-z0-9])(sk|pk|rk|gh[opsur]|github_pat|glpat|xox[a-z]|xapp|akia|asia|ntn|secret|lin|hf|npm|pypi|eyj)[a-z0-9]*[-_]?[a-z0-9_-]{12,}`)
	longRandom   = regexp.MustCompile(`[A-Za-z0-9_+/=-]{28,}`)
	hasDigit     = regexp.MustCompile(`\d`)
)

// secretWord says whether a word of a setup may be a key. It is wrong on the careful side: a word that is left out is
// typed in again, a key that is shown is out.
func secretWord(s string) bool {
	if secretValue.MatchString(s) || knownKey.MatchString(s) {
		return true
	}
	return !strings.ContainsAny(s[:min(1, len(s))], "/.~@") && slices.ContainsFunc(longRandom.FindAllString(s, -1), hasDigit.MatchString)
}

// word quotes a word of a command line when it needs it.
func word(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'\\") {
		return s
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// skills collects each folder with a SKILL.md, and the text files below it.
func (s *scan) skills(files []File) {
	roots, sizes := map[string]int{}, map[int]int{} // by folder, by skill
	for i := range files {
		if f := &files[i]; f.base() == "SKILL.md" && !ignored.MatchString(f.Path) {
			if _, ok := roots[path.Dir(f.Path)]; ok {
				continue
			}
			if len(s.found.Skills) == maxSkills {
				s.found.note("Only the first %d skills are read.", maxSkills)
				break
			}
			roots[path.Dir(f.Path)] = len(s.found.Skills)
			s.found.Skills = append(s.found.Skills, Skill{Path: path.Dir(f.Path), Files: map[string]string{}})
			s.found.source(toolOr(f.Path, Claude))
		}
	}
	if len(roots) == 0 {
		return
	}
	for i := range files {
		f := &files[i]
		if ignored.MatchString(f.Path) {
			continue
		}
		for dir := path.Dir(f.Path); ; dir = path.Dir(dir) {
			if at, ok := roots[dir]; ok {
				sk := &s.found.Skills[at]
				rel := f.Path
				if dir != "." {
					rel = strings.TrimPrefix(f.Path, dir+"/")
				}
				if rel != "SKILL.md" && len(sk.Files) >= maxSkillFiles-1 { // room is kept for SKILL.md, which may come later
					s.found.note("Some files of the skill %s are left out: it has too many.", short(dir))
					break
				}
				t, err := f.readText(maxSkillFile)
				if err != nil {
					s.found.note("%s is left out of its skill: it is too large or not text.", short(f.Path))
					break
				}
				if sizes[at] += len(t); sizes[at] > maxSkillTotal {
					s.found.note("Some files of the skill %s are left out: together they are too large.", short(dir))
					break
				}
				sk.Files[rel] = t
				break
			}
			if dir == "." || dir == "/" {
				break
			}
		}
	}
}

func toolOr(p, other string) string {
	if t := toolOf(p); t != otherApp {
		return t
	}
	return other
}

// leftOut says what is in the files that Outpost has no place for, so nobody thinks it came along.
func (s *scan) leftOut(files []File) {
	var zips, html, agents int
	for i := range files {
		p, low := "/"+strings.ToLower(files[i].Path), strings.ToLower(files[i].base())
		switch {
		case strings.HasSuffix(low, ".zip"):
			zips++
		case (low == "myactivity.html" || low == "my activity.html") && strings.Contains(p, "gemini"):
			html++
		case strings.HasSuffix(low, ".md") && (strings.Contains(p, ".claude/agents/") || strings.Contains(p, ".claude/commands/")):
			agents++
		}
	}
	if zips > 0 {
		s.found.note("There are zip files inside the zip. Unpack it, then add the zips inside it.")
	}
	if html > 0 {
		s.found.note("The Gemini activity is a web page. In Google Takeout, set the format of activity records to JSON and export again.")
	}
	if agents > 0 {
		s.found.note("Claude Code's own agents and commands are left out. What you still need can become a skill.")
	}
}
