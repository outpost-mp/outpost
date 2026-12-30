package main

// Skills in chats (skills.go has the store). They ride the chat tools (clusterTools, cluster_tools.go), so they
// follow the same rules: none for small models or cloud models, notes under the answer, and cards for anything
// that makes something. The model sees each enabled skill's name and description; use_skill loads the text,
// read_skill_file one of its files, save_skill offers to save a skill (always a card, never Always allow), and a
// loaded skill whose allowed-tools names make_image or make_3d_model unlocks that tool from the next round.

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	toolUseSkill      = "use_skill"
	toolReadSkillFile = "read_skill_file"
	toolSaveSkill     = "save_skill"
	toolMakeImage     = "make_image"
	toolMake3D        = "make_3d_model"

	skillListMax      = 12  // more than this: list only the best matches for the message
	skillListShort    = 8   // how many the shortlist keeps
	skillDescInPrompt = 200 // characters of each description in the system message
	skillCardQuote    = 800 // characters of SKILL.md shown on the save card
)

var skillToolDefs = map[string]agentTool{
	toolUseSkill: {Name: toolUseSkill, Description: "Loads one of the listed skills: instructions for a particular kind of job. Use when: the person's request matches a skill's description; call it before you answer, then follow the instructions. Not for: making a new skill (use save_skill).",
		Params: objSchema([]string{"name"}, map[string]any{"name": str("the skill's name as listed, e.g. 3d-modeling")})},
	toolReadSkillFile: {Name: toolReadSkillFile, Description: "Returns one file that a loaded skill lists (an example, a reference, a script). Use when: the skill's instructions point to the file. Not for: the skill's main text (use use_skill).",
		Params: objSchema([]string{"name", "path"}, map[string]any{"name": str("the skill's name"), "path": str("the file's path as the skill lists it, e.g. examples/one.md")})},
	toolSaveSkill: {Name: toolSaveSkill, Description: "Offers the person a skill to save: they see it and decide. Use when: the person asks you to make a skill, to save a way of doing something as a skill, or to change one of their own skills (same name makes a new version). Not for: using a skill (use use_skill).",
		Params: objSchema([]string{"name", "description", "instructions"}, map[string]any{
			"name":          str("short name: lower-case letters, digits and dashes, e.g. release-notes"),
			"description":   str("one or two sentences that say when to use the skill, starting with 'Use when'"),
			"instructions":  str("the skill's text in Markdown: what to do, step by step, with any rules and an example"),
			"files":         map[string]any{"type": "object", "description": "optional extra text files, path to content, e.g. {\"examples/one.md\": \"…\"}; files of the skill that are not named stay, an empty text removes one", "additionalProperties": map[string]any{"type": "string"}},
			"allowed_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": skillToolNames}, "description": "optional: make_image or make_3d_model if the skill makes pictures or 3D models"},
		})},
	toolMakeImage: {Name: toolMakeImage, Description: "Starts a picture on one of the person's nodes after they say yes; it appears on the Images page. Use when: a loaded skill says to make the picture. Not for: describing a picture in words.",
		Params: objSchema([]string{"prompt"}, map[string]any{"prompt": str("what to draw, most important first"), "negative": str("optional: what must not appear"),
			"width": map[string]any{"type": "integer", "description": "optional width in pixels"}, "height": map[string]any{"type": "integer", "description": "optional height in pixels"}})},
	toolMake3D: {Name: toolMake3D, Description: "Starts a 3D model (OpenSCAD, rendered to STL on a node) after the person says yes; it appears on the 3D page. Use when: a loaded skill says to make the model and you have every size. Not for: questions about 3D printing.",
		Params: objSchema([]string{"description"}, map[string]any{"description": str("the whole part, understandable on its own: purpose, overall size in mm, every hole and cut-out with size and position")})},
}

// skillTools is what one chat answer can do with skills.
type skillTools struct {
	c        *Controller
	uid      string
	list     []*Skill // the person's enabled skills
	listed   []*Skill // the ones named in the system message
	mu       sync.Mutex
	loaded   []*Skill        // loaded in this answer
	unlocked map[string]bool // make_image / make_3d_model after a skill that allows them was loaded
	pending  []agentTool     // unlocked tools not yet offered
	held     bool            // chat_slow.go: held back behind more_tools
}

// newSkillTools is nil when skills are off for the cluster.
func (c *Controller) newSkillTools(uid, query string) *skillTools {
	if !c.skillsOn() {
		return nil
	}
	st := &skillTools{c: c, uid: uid, list: c.enabledSkills(uid), unlocked: map[string]bool{}}
	st.listed = shortlistSkills(st.list, query)
	return st
}

// shortlistSkills keeps every skill when there are few, else the ones whose name and description share the most
// words with the message (the person's own and shared skills break ties, as they are what the person made or chose).
func shortlistSkills(list []*Skill, query string) []*Skill {
	if len(list) <= skillListMax {
		return list
	}
	words := map[string]bool{}
	split := func(s string) []string { // words of any alphabet
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) })
	}
	for _, w := range split(query) {
		if len(w) > 2 {
			words[w] = true
		}
	}
	type scored struct {
		s *Skill
		n int
	}
	var sc []scored
	for _, s := range list {
		n := 0
		for _, w := range split(s.Name + " " + s.Description) {
			if words[w] {
				n++
			}
		}
		sc = append(sc, scored{s, n})
	}
	sort.SliceStable(sc, func(i, j int) bool {
		if sc[i].n != sc[j].n {
			return sc[i].n > sc[j].n
		}
		return !sc[i].s.Builtin && sc[j].s.Builtin // the person's own and shared skills first: with 17 built-ins they would drop out
	})
	out := make([]*Skill, 0, skillListShort)
	for _, x := range sc[:skillListShort] {
		out = append(out, x.s)
	}
	return out
}

func (st *skillTools) system() string {
	if st == nil || st.held {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nSkills are instructions written for particular jobs.")
	switch {
	case st.shortlisted():
		// The list depends on the newest message, so it goes next to that message (front()), not here: a system
		// message that changed every turn would make the node read the whole chat again (live lab run 16).
		b.WriteString(" When the person's request matches a skill, call use_skill with its name before you answer, then follow it. The skills that match the newest message are listed just after it.")
	case len(st.listed) > 0:
		b.WriteString(" When the person's request matches a skill below, call use_skill with its name before you answer, then follow it. Skills:")
		b.WriteString(st.listText())
	}
	b.WriteString("\nIf the person asks you to make a skill, to keep a way of doing something as a skill, or to change one of their own skills, call save_skill with the whole skill; they see it and decide whether to save it.")
	return b.String()
}

// shortlisted reports whether only the skills that match the newest message are offered.
func (st *skillTools) shortlisted() bool {
	return st != nil && len(st.listed) > 0 && len(st.listed) < len(st.list)
}

func (st *skillTools) listText() string {
	var b strings.Builder
	for _, s := range st.listed {
		fmt.Fprintf(&b, "\n- %s: %s", s.Name, clip(s.Description, skillDescInPrompt))
	}
	return b.String()
}

// front is the shortlist, put after the newest message ("" when every skill is in the system message).
func (st *skillTools) front() string {
	if st.isHeld() || !st.shortlisted() {
		return ""
	}
	return fmt.Sprintf("\n\n[Skills that match this message (%d of the person's %d):%s]", len(st.listed), len(st.list), st.listText())
}

func (st *skillTools) names() []string {
	if st == nil {
		return nil
	}
	n := []string{toolSaveSkill}
	if len(st.list) > 0 {
		n = append([]string{toolUseSkill, toolReadSkillFile}, n...)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, t := range skillToolNames {
		if st.unlocked[t] {
			n = append(n, t)
		}
	}
	return n
}

// tools are the definitions offered from the first round (unlocked ones come through takeExpanded).
func (st *skillTools) tools() []agentTool {
	if st == nil || st.held {
		return nil
	}
	return st.defs()
}

// defs is tools, held back or not.
func (st *skillTools) defs() []agentTool {
	var out []agentTool
	for _, n := range st.names() {
		if !slices.Contains(skillToolNames, n) {
			out = append(out, skillToolDefs[n])
		}
	}
	return out
}

func (st *skillTools) has(name string) bool { return st != nil && slices.Contains(st.names(), name) }

// takeExpanded returns tools unlocked since the last round (once each).
func (st *skillTools) takeExpanded() []agentTool {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	p := st.pending
	st.pending = nil
	return p
}

// find returns the skill of that name: the one loaded in this answer, else the first in the list. A shared skill may have
// the name of one of the person's own, and the one they picked is meant then.
func (st *skillTools) find(name string) *Skill {
	name = strings.TrimSpace(strings.ToLower(name))
	st.mu.Lock()
	loaded := slices.Clone(st.loaded)
	st.mu.Unlock()
	for _, s := range append(loaded, st.list...) {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// run is one skill tool call.
func (st *skillTools) run(ctx context.Context, ct *clusterTools, name string, a map[string]any) string {
	switch name {
	case toolUseSkill:
		return st.use(ct, argStr(a, "name"))
	case toolReadSkillFile:
		s := st.find(argStr(a, "name"))
		if s == nil {
			return "Error: no skill named " + argStr(a, "name") + " is available."
		}
		files, _, err := st.c.skillFiles(st.uid, s.ID, 0)
		if err != nil {
			return "Error: " + err.Error()
		}
		p, err := cleanSkillPath(argStr(a, "path"))
		if err != nil {
			return "Error: " + err.Error()
		}
		body, ok := files[p]
		if !ok {
			return "Error: the skill has no file " + p + ". Its files: " + strings.Join(skillFileList(files), ", ")
		}
		st.markOutside(ct, s)
		ct.note("Read " + p + " from skill " + s.Name)
		return body
	case toolSaveSkill:
		return st.save(ctx, ct, a)
	case toolMakeImage:
		return st.makeImage(ctx, ct, a)
	case toolMake3D:
		return st.make3D(ctx, ct, a)
	}
	return "unknown tool " + name
}

func (st *skillTools) use(ct *clusterTools, name string) string {
	s := st.find(name)
	if s == nil {
		var names []string
		for _, x := range st.list {
			names = append(names, x.Name)
		}
		if len(names) == 0 {
			return "Error: the person has no skills turned on."
		}
		return "Error: no skill named " + name + ". The skills: " + strings.Join(names, ", ")
	}
	files, v, err := st.c.skillFiles(st.uid, s.ID, 0)
	if err != nil {
		return "Error: " + err.Error()
	}
	_, _, body, _ := parseFrontMatter(files[skillMDName])
	var b strings.Builder
	fmt.Fprintf(&b, "Skill %s (version %d). Follow these instructions for this request.\n\n%s", s.Name, v.N, strings.TrimSpace(body))
	if fl := skillFileList(files); len(fl) > 1 {
		fmt.Fprintf(&b, "\n\nFiles in this skill (read one with read_skill_file): %s. In run_code they are also in the folder skills/%s/.", strings.Join(fl[1:], ", "), s.Name)
	}
	st.markOutside(ct, s)
	st.unlock(s)
	if len(s.Tools) > 0 {
		fmt.Fprintf(&b, "\n\nThis skill lets you call %s; the person is asked before it runs.", strings.Join(s.Tools, " and "))
	}
	ct.note("Used skill " + s.Name)
	return b.String()
}

// runFiles are the extra files (not SKILL.md) of the skills loaded in this answer, as run_code inputs under
// skills/<name>/<path>. Paths were cleaned when the skill was saved (cleanSkillPath) and are cleaned again here.
// outside reports whether a version read now came from outside (the version may be newer than the one loaded).
func (st *skillTools) runFiles() (in []FileEntry, outside bool) {
	if st == nil {
		return nil, false
	}
	st.mu.Lock()
	loaded := slices.Clone(st.loaded)
	st.mu.Unlock()
	total := 0
	for _, s := range loaded {
		f, o := st.c.skillRunFiles(st.uid, s, &total)
		in, outside = append(in, f...), outside || o
	}
	return in, outside
}

// maxSkillRunBytes caps what the skills of one answer add to each run (every run sends them again).
const maxSkillRunBytes = 2 << 20

// winReserved are file names Windows cannot create, whatever the extension.
var winReserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)

// skillRunFiles is one skill's extra files as run_code inputs under skills/<name>/, and whether the version read
// came from outside. total counts the bytes of this answer's skill inputs so far; files past maxSkillRunBytes are left out.
func (c *Controller) skillRunFiles(uid string, s *Skill, total *int) ([]FileEntry, bool) {
	files, v, err := c.skillFiles(uid, s.ID, 0)
	if err != nil {
		return nil, s.current().Outside
	}
	var out []FileEntry
	for _, p := range skillFileList(files) {
		cp, err := cleanSkillPath(p)
		if err != nil || cp == skillMDName || *total+len(files[p]) > maxSkillRunBytes {
			continue
		}
		bad := false
		for _, seg := range strings.Split(cp, "/") { // a Windows node could not write these, and the run would fail
			bad = bad || winReserved.MatchString(seg) || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ")
		}
		if bad {
			continue
		}
		*total += len(files[p])
		out = append(out, inlineEntry("skills/"+s.Name+"/"+cp, []byte(files[p])))
	}
	return out, v.Outside || s.current().Outside
}

// pickedSkillRunFiles gives run_code the files of the skill picked for the chat's newest message when the answer
// has no skill tools (a cloud model, or a project chat): its text is in the system message and may name them.
// A picked skill from outside makes the run count as outside text.
func (c *Controller) pickedSkillRunFiles(ch *Chat) (in []FileEntry, outside bool) {
	if ch == nil || !c.skillsOn() {
		return nil, false
	}
	ch.mu.Lock()
	id, owner := lastUserSkill(ch.Messages), ch.Owner
	ch.mu.Unlock()
	if id == "" {
		return nil, false
	}
	uid := ownerID(owner)
	s := c.skillFor(uid, id)
	if s == nil {
		return nil, false
	}
	total := 0
	return c.skillRunFiles(uid, s, &total)
}

// markOutside makes the answer count as having read outside text when the skill's current version came from outside
// (an upload, or a save from an answer that read the web): its instructions could have been written by a stranger,
// so every action card shows, whatever Always allow says.
func (st *skillTools) markOutside(ct *clusterTools, s *Skill) {
	if s.current().Outside {
		ct.setTainted()
	}
}

// unlock offers the tools the skill's allowed-tools names from the next round.
func (st *skillTools) unlock(s *Skill) {
	st.mu.Lock()
	for _, t := range s.Tools {
		if !st.unlocked[t] {
			st.unlocked[t] = true
			st.pending = append(st.pending, skillToolDefs[t])
		}
	}
	if !slices.ContainsFunc(st.loaded, func(x *Skill) bool { return x.ID == s.ID }) {
		st.loaded = append(st.loaded, s)
	}
	st.mu.Unlock()
}

// picked applies a skill the person chose for this message (its text is already in the system message): it unlocks
// the skill's tools at once and marks the answer when the skill came from outside.
func (st *skillTools) picked(ct *clusterTools, id string) {
	if st == nil || id == "" {
		return
	}
	for _, s := range st.list {
		if s.ID == id {
			st.markOutside(ct, s)
			st.unlock(s)
			return
		}
	}
}

// buildSkillMD writes a SKILL.md from save_skill's arguments.
func buildSkillMD(name, desc, body string, tools []string) string {
	desc = strings.Join(strings.Fields(desc), " ")
	var b strings.Builder
	fmt.Fprintf(&b, "---\nname: %s\ndescription: %s\n", name, yamlQuote(desc))
	if len(tools) > 0 {
		fmt.Fprintf(&b, "allowed-tools: %s\n", strings.Join(tools, ", "))
	}
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(body))
	b.WriteString("\n")
	return b.String()
}

// yamlQuote quotes a one-line value when it holds characters that would change its meaning.
func yamlQuote(s string) string {
	if s == "" || strings.ContainsAny(s, ":#\"'[]{}&*!|>%@`") || strings.HasPrefix(s, "-") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}

func (st *skillTools) save(ctx context.Context, ct *clusterTools, a map[string]any) string {
	name := strings.ToLower(strings.Trim(argStr(a, "name"), " \t\r\n\"'`")) // some models send it in quotes
	var tools []string
	if l, ok := a["allowed_tools"].([]any); ok {
		for _, t := range l {
			if s, ok := t.(string); ok {
				tools = append(tools, s)
			}
		}
	}
	files := map[string]string{skillMDName: buildSkillMD(name, argStr(a, "description"), argStr(a, "instructions"), tools)}
	if f, ok := a["files"].(map[string]any); ok {
		for p, v := range f {
			if s, ok := v.(string); ok && !strings.EqualFold(strings.TrimSpace(p), skillMDName) {
				files[p] = s
			}
		}
	}
	own := st.c.ownSkillByName(st.uid, name)
	var kept []string // files of the version before that the call does not mention
	keptOutside, unread := false, ""
	if own != nil {
		old, v, err := st.c.skillFiles(st.uid, own.ID, 0)
		if err != nil {
			unread = "The files of the version before cannot be read, so none of them is kept. "
		}
		if _, said := a["allowed_tools"]; !said {
			files[skillMDName] = buildSkillMD(name, argStr(a, "description"), argStr(a, "instructions"), own.Tools)
			keptOutside = v.Outside && len(own.Tools) > 0
		}
		given := map[string]bool{}
		for p := range files {
			if cp, err := cleanSkillPath(p); err == nil {
				given[cp] = true
			}
			if files[p] == "" { // taken out of the skill
				delete(files, p)
			}
		}
		for _, p := range skillFileList(old) {
			if p != skillMDName && !given[p] {
				files[p], kept, keptOutside = old[p], append(kept, p), keptOutside || v.Outside
			}
		}
	}
	clean, m, warn, err := checkSkillFiles(files)
	if err != nil {
		return "Error: " + err.Error() + ". Fix it and call save_skill again."
	}
	title := "Save skill " + m.Name + "?"
	if own != nil {
		title = fmt.Sprintf("Update skill %s to version %d?", m.Name, own.current().N+1)
	}
	note := "Files: " + strings.Join(skillFileList(clean), ", ") + " · You can change it later on the Skills page."
	if len(kept) > 0 {
		note = "Kept as they are: " + strings.Join(kept, ", ") + ". " + note
	}
	note = unread + note
	if len(warn) > 0 {
		note += " " + strings.Join(warn, " ")
	}
	tainted := ct.isTainted() || outsideFromCT(ct)
	if tainted {
		note = "Parts of this answer came from outside the cluster (the web, a link or a connector): read the skill before you save it. " + note
	}
	quote := clean[skillMDName]
	if r := []rune(quote); len(r) > skillCardQuote {
		quote = string(r[:skillCardQuote]) + "…"
	}
	if !ct.askNoAlways(ctx, toolSaveSkill, title, m.Description, quote, note) {
		return actionDeclined
	}
	src := "made in chat"
	if t := st.c.chatTitleOf(ct.chatID); t != "" {
		src = "made in chat “" + clip(t, 60) + "”"
	}
	if tainted {
		src += " (the answer used outside text)"
	}
	id := ""
	if own != nil {
		id = own.ID
	}
	x, _, err := st.c.saveSkillVersion(st.uid, id, clean, src, tainted || keptOutside)
	if err != nil {
		return "Error: could not save the skill: " + err.Error()
	}
	ct.note(fmt.Sprintf("Saved skill %s (version %d)", x.Name, x.current().N))
	return fmt.Sprintf("Saved skill %s, version %d. It is on the Skills page (%s) and every chat of the person's can use it now.", x.Name, x.current().N, st.c.mcpLink("/skills/"+x.ID))
}

func outsideFromCT(ct *clusterTools) bool { return ct.flag.get() }

// readyImageModel is the first picture model a node can draw with now, or "". why then says what keeps the nodes that have
// one from it ("" when no node has a picture model).
func (c *Controller) readyImageModel() (model, why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gens == nil {
		return "", ""
	}
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	for i := range imageCatalog {
		d := &imageCatalog[i]
		if d.Kind != genImage || d.Input == inputRequired || d.Restricted && c.gens.settings.Accepted[d.ID].IsZero() {
			continue
		}
		nodes := c.genNodesFramesLocked(d, d.Size, d.DefaultHeight(), d.Frames)
		for _, n := range nodes {
			if n.Online && n.CanRun {
				return d.ID, ""
			}
		}
		if why == "" && slices.ContainsFunc(nodes, func(n GenNode) bool { return n.HasModel }) {
			why = "No node can run " + d.Label + " right now. " + whyNoNode(nodes)
		}
	}
	return "", why
}

func (st *skillTools) makeImage(ctx context.Context, ct *clusterTools, a map[string]any) string {
	prompt := strings.TrimSpace(argStr(a, "prompt"))
	if prompt == "" {
		return "Error: prompt is required."
	}
	model, why := st.c.readyImageModel()
	if why != "" {
		return why
	}
	if model == "" {
		return "No node can draw pictures yet. Tell the person an admin can download an image model on the Images page."
	}
	w, h := intArg(a, "width"), intArg(a, "height")
	if w < 0 || h < 0 || w > 2048 || h > 2048 {
		w, h = 0, 0
	}
	if !ct.confirm(ctx, toolMakeImage, "Make an image?", "", prompt, "Model: "+model+". It appears on the Images page.") {
		return actionDeclined
	}
	rec, err := st.c.newGen(GenRequest{Owner: st.uid, Model: model, Prompt: prompt, Negative: argStr(a, "negative"), Width: w, Height: h}, "chat")
	if err != nil {
		return "Could not start the picture: " + err.Error()
	}
	ct.note("Started a picture")
	return fmt.Sprintf("Started the picture (%s). It appears on the Images page: %s", rec.ID, st.c.mcpLink("/image"))
}

func (st *skillTools) make3D(ctx context.Context, ct *clusterTools, a map[string]any) string {
	desc := strings.TrimSpace(argStr(a, "description"))
	if desc == "" {
		return "Error: description is required."
	}
	if st.c.cad == nil {
		return "3D models are not available on this controller."
	}
	if _, _, ok := st.c.openscadNodeFor(st.uid); !ok && st.c.cad.renderStub == nil {
		return st.c.noOpenSCADFor(st.uid)
	}
	if !ct.confirm(ctx, toolMake3D, "Make a 3D model?", "", desc, "A node writes OpenSCAD and renders it to STL. It appears on the 3D page.") {
		return actionDeclined
	}
	rec, _, err := st.c.newCad(st.uid, cadNewReq{Prompt: desc})
	if err != nil {
		return "Could not start the 3D model: " + err.Error()
	}
	ct.note("Started a 3D model")
	return fmt.Sprintf("Started the 3D model (%s). It appears on the 3D page: %s", rec.ID, st.c.mcpLink("/cad"))
}

// askNoAlways shows an action card that has no Always allow (save_skill): only a click on yes counts.
func (ct *clusterTools) askNoAlways(ctx context.Context, kind, title, what, quote, note string) bool {
	if ct.chatID == "" {
		return false
	}
	p := &ChatPrompt{State: "action", ID: newID("act"), Kind: kind, Title: title, What: what, Quote: quote, Note: note, NoAlways: true,
		Seconds: int(clusterAskTimeout / time.Second), Deadline: time.Now().Add(clusterAskTimeout).UnixMilli()}
	ans := ct.c.askChat(ctx, ct.chatID, p, clusterAskTimeout)
	ct.c.setChatPrompt(ct.chatID, nil)
	if ans == "yes" || ans == "always" { // nothing is remembered: the next skill asks again
		markActed(ctx)
		return true
	}
	skipped := "Skipped: " + strings.ToLower(strings.TrimSuffix(title, "?"))
	if kind == toolSaveSkill { // an SSH command or an API request saves nothing anyway
		skipped += " (not saved)"
	}
	ct.note(skipped)
	return false
}

// ---- a skill picked by hand ----

// explicitSkillText is the system text for a skill the person picked for one message (＋ menu or /name). It works
// with any model, also one that cannot call tools.
func (c *Controller) explicitSkillText(uid, id string) (string, string) {
	if id == "" || !c.skillsOn() {
		return "", ""
	}
	s := c.skillFor(uid, id)
	if s == nil {
		return "", ""
	}
	files, _, err := c.skillFiles(uid, id, 0)
	if err != nil {
		return "", ""
	}
	_, _, body, _ := parseFrontMatter(files[skillMDName])
	return fmt.Sprintf("\n\nThe person picked the skill %s for this message. Follow its instructions:\n\n%s", s.Name, strings.TrimSpace(body)), s.Name
}

// chatTitleOf is a chat's title, or "".
func (c *Controller) chatTitleOf(id string) string {
	ch := c.getChat(id)
	if ch == nil {
		return ""
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.Title
}

// pickedSkill checks a skill id sent with a message: "" is none; otherwise it must be an enabled skill uid can see.
func (c *Controller) pickedSkill(uid, id string) (*Skill, bool) {
	if id == "" {
		return nil, true
	}
	if !c.skillsOn() {
		return nil, false
	}
	for _, s := range c.enabledSkills(uid) {
		if s.ID == id {
			return s, true
		}
	}
	return nil, false
}

// chatPickedSkill is the skill picked for the chat's newest user message, or "".
func (c *Controller) chatPickedSkill(id string) string {
	ch := c.getChat(id)
	if ch == nil {
		return ""
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return lastUserSkill(ch.Messages)
}

// lastUserSkill is the skill picked for the newest user message, or "".
func lastUserSkill(msgs []ChatMsg) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Skill
		}
	}
	return ""
}
