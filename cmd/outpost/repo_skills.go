package main

// The skills a project's own files bring (.claude/skills/<name>/SKILL.md, the layout of Claude Code), used in the
// project's threads: by the project chat through the repo_skill tool, and in a task's prompts (repo_skills_task.go).
//
// They are text that anyone who can push to the repository may have written, and they steer a model. So a skill does
// nothing until the project's owner, signed in at the web UI, has read and approved it. What is approved is one exact
// content: a hash over every file of the skill's folder. A skill is used only while the folder in the files at hand
// (the project's, or a task's own copy) still has that hash, and the text the model gets is the text that was hashed.
// Any change, also in a file beside SKILL.md, makes it wait for approval again.
//
// Saved in the project's folder: skills.json (the approvals) and skills-approved/<name>.json (the approved text, only
// to show the owner what changed). A file that is missing or damaged means that nothing is approved.
// repoSkillMu is a leaf lock around those files.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	repoSkillsPath    = ".claude/skills"
	maxRepoSkills     = 60
	maxRepoSkillFiles = 100
	maxRepoSkillBytes = 512 << 10 // all files of one skill
	maxRepoSkillList  = 4000      // characters of the list in a prompt
)

// repoSkill is one skill folder as it is in the files now.
type repoSkill struct {
	Name        string // the folder's name
	Description string
	Manual      bool              // disable-model-invocation: only used when it is asked for by name
	Hash        string            // over every file; "" when Bad is set
	Bad         string            // why it cannot be used, whatever the owner says
	Files       map[string][]byte // by path in the folder
}

func (s *repoSkill) names() []string { return slices.Sorted(maps.Keys(s.Files)) }

func (s *repoSkill) others() []string {
	return slices.DeleteFunc(s.names(), func(p string) bool { return p == skillMDName })
}

// body is SKILL.md without its front matter.
func (s *repoSkill) body() string {
	_, _, body, _ := parseFrontMatter(string(s.Files[skillMDName]))
	return strings.TrimSpace(body)
}

// repoSkillHash covers the names and the whole content of the files, each with its length in front, so that no two
// different folders give the same input.
func repoSkillHash(files map[string][]byte) string {
	h := sha256.New()
	put := func(b []byte) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(b)))
		h.Write(n[:])
		h.Write(b)
	}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		put([]byte(p))
		put(files[p])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// repoSkillDir is the skills folder of repo, "" when there is none. A link anywhere on the way counts as none.
func repoSkillDir(repo string) string {
	dir := repo
	for _, seg := range strings.Split(repoSkillsPath, "/") {
		dir = filepath.Join(dir, seg)
		if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
			return ""
		}
	}
	return dir
}

// inRepoSkills reports whether the path rel of a project is in the skills folder, also as a disk that ignores case has it.
func inRepoSkills(rel string) bool {
	return len(rel) >= len(repoSkillsPath) && strings.EqualFold(rel[:len(repoSkillsPath)], repoSkillsPath) && (len(rel) == len(repoSkillsPath) || rel[len(repoSkillsPath)] == '/')
}

// readRepoSkills reads every skill folder of repo, by name, or those that want picks. One that .outpostignore hides,
// also in part, is left out.
func readRepoSkills(repo string, want ...func(name string) bool) []*repoSkill {
	dir := repoSkillDir(repo)
	if dir == "" {
		return nil
	}
	ignored := loadIgnore(repo).each()
	entries, _ := os.ReadDir(dir)
	var out []*repoSkill
	for _, e := range entries {
		if !e.IsDir() || len(out) == maxRepoSkills || len(want) > 0 && !want[0](e.Name()) {
			continue
		}
		s := &repoSkill{Name: e.Name()}
		if _, err := os.Lstat(filepath.Join(dir, e.Name(), skillMDName)); err != nil {
			continue // no skill
		}
		err := s.read(filepath.Join(dir, e.Name()), func(rel string) bool { return ignored(repoSkillsPath + "/" + e.Name() + "/" + rel) })
		if errors.Is(err, errSkillHidden) {
			continue
		}
		if err == nil {
			err = s.look()
		}
		if err != nil {
			s.Bad, s.Files = err.Error(), nil
		} else {
			s.Hash = repoSkillHash(s.Files)
		}
		out = append(out, s)
	}
	return out
}

var errSkillHidden = errors.New("hidden by " + ignoreFileName)

// read takes in all files of the folder. Anything that could make the content depend on something outside it (a link,
// a device) is refused.
func (s *repoSkill) read(dir string, ignored func(rel string) bool) error {
	s.Files = map[string][]byte{}
	total := 0
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("its files could not be read")
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		switch {
		case ignored(rel):
			return errSkillHidden
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is a link; a skill has to hold its files itself", clip(rel, 80))
		case len(s.Files) == maxRepoSkillFiles:
			return fmt.Errorf("it has more than %d files", maxRepoSkillFiles)
		}
		f, err := os.Open(p)
		if err != nil {
			return errors.New("its files could not be read")
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, int64(maxRepoSkillBytes-total)+1))
		if err != nil {
			return errors.New("its files could not be read")
		}
		if total += len(b); total > maxRepoSkillBytes {
			return fmt.Errorf("its files are larger than %d KB together", maxRepoSkillBytes>>10)
		}
		s.Files[rel] = b
		return nil
	})
}

// look checks SKILL.md and takes the description from it. As in Claude Code the folder gives the name, and the first
// lines of the text stand in for a description that is missing.
func (s *repoSkill) look() error {
	if !skillNameRe.MatchString(s.Name) {
		return errors.New("its folder name must be lower-case letters, digits and dashes")
	}
	md, ok := s.Files[skillMDName]
	switch {
	case !ok:
		return errors.New("SKILL.md could not be read")
	case !skillText(string(md)):
		return errors.New("SKILL.md is not a text file")
	case len(md) > maxSkillMD:
		return fmt.Errorf("SKILL.md is larger than %d KB", maxSkillMD>>10)
	}
	for _, p := range s.others() {
		// The owner can't be shown it whole, and a tool that reads files would still give a model its text.
		if b := s.Files[p]; !skillText(string(b)) && textFile(b) {
			return fmt.Errorf("%s can't be shown to you whole, but a model could read it (text has to be UTF-8)", clip(p, 80))
		}
	}
	f, _, body, _ := parseFrontMatter(string(md))
	s.Description = oneLine(f["description"])
	if s.Description == "" {
		for _, para := range strings.Split(body, "\n\n") {
			if para = oneLine(para); para != "" && !strings.HasPrefix(para, "#") {
				s.Description = para
				break
			}
		}
	}
	s.Description = clip(s.Description, maxSkillDesc)
	s.Manual = strings.EqualFold(f["disable-model-invocation"], "true")
	if s.body() == "" {
		return errors.New("SKILL.md has no instructions in it")
	}
	return nil
}

// ---- approvals ----

type repoSkillOK struct {
	Hash string    `json:"hash"`
	At   time.Time `json:"at"`
	By   string    `json:"by,omitempty"` // user id
}

var repoSkillMu sync.Mutex

// repoSkillsOK reads what is approved in the project folder dir. Anything that cannot be read is not approved.
func repoSkillsOK(dir string) map[string]repoSkillOK {
	repoSkillMu.Lock()
	defer repoSkillMu.Unlock()
	return repoSkillsOKLocked(dir)
}

func repoSkillsOKLocked(dir string) map[string]repoSkillOK {
	out := map[string]repoSkillOK{}
	b, err := os.ReadFile(filepath.Join(dir, "skills.json"))
	if err == nil && json.Unmarshal(b, &out) != nil || out == nil {
		log.Printf("%s is damaged, so no skill of the project's files is approved", filepath.Join(dir, "skills.json"))
		return map[string]repoSkillOK{}
	}
	return out
}

// approvedText is the text of a skill as it was approved, kept to show later what changed.
type approvedText struct {
	Hash  string            `json:"hash"` // the approval it goes with
	Files map[string]string `json:"files"`
}

func approvedCopy(dir, name string) string {
	return filepath.Join(dir, "skills-approved", name+".json")
}

// saveRepoSkills approves the skills in add and takes back the approval of those in drop.
func saveRepoSkills(dir, uid string, add []*repoSkill, drop []string) error {
	repoSkillMu.Lock()
	defer repoSkillMu.Unlock()
	if _, err := os.ReadFile(filepath.Join(dir, "skills.json")); err != nil && !os.IsNotExist(err) {
		return err // written over now, the other approvals would be gone
	}
	ok := repoSkillsOKLocked(dir)
	for _, name := range drop {
		delete(ok, name)
	}
	if len(add) > 0 {
		if err := os.MkdirAll(filepath.Join(dir, "skills-approved"), 0o700); err != nil {
			return err
		}
	}
	for _, s := range add {
		text := map[string]string{}
		for p, b := range s.Files {
			if skillText(string(b)) {
				text[p] = string(b)
			}
		}
		b, _ := json.Marshal(approvedText{s.Hash, text})
		if err := writeFileAtomic(approvedCopy(dir, s.Name), b, 0o600); err != nil {
			return err
		}
		ok[s.Name] = repoSkillOK{Hash: s.Hash, At: time.Now(), By: ownerID(uid)}
	}
	b, _ := json.MarshalIndent(ok, "", "  ")
	if err := writeFileAtomic(filepath.Join(dir, "skills.json"), b, 0o600); err != nil {
		return err
	}
	for _, name := range drop {
		if skillNameRe.MatchString(name) {
			os.Remove(approvedCopy(dir, name))
		}
	}
	return nil
}

// approvedRepoSkills are the skills in repo that the owner of the project in dir approved as they are now.
// waiting names the others that could be used. With want only the skills it picks are looked at.
func approvedRepoSkills(dir, repo string, want ...func(name string) bool) (use []*repoSkill, waiting []string) {
	all := readRepoSkills(repo, want...)
	if len(all) == 0 {
		return nil, nil
	}
	ok := repoSkillsOK(dir)
	for _, s := range all {
		switch {
		case s.Bad != "" || s.Hash == "":
		case ok[s.Name].Hash == s.Hash:
			use = append(use, s)
		default:
			waiting = append(waiting, s.Name)
		}
	}
	return use, waiting
}

// ---- which skill a text asks for ----

// asksForSkill reports whether text names the skill: "/name", "the skill name", "the name skill", and for a name with a
// dash or a digit in it, which is no everyday word, the name alone. A file's name (release-notes.md) is no such thing.
func asksForSkill(text, name string) bool {
	n := regexp.QuoteMeta(name)
	q := "[\"'`*“”‘’]*"
	end := `(?:$|[^\w.-]|\.(?:$|\W))`
	pats := []string{
		`(?:^|\s)` + q + `/` + n + end,
		`\bskills?\b:?\s+(?:named\s+|called\s+)?` + q + n + end,
		`(?:^|[^\w./-])` + q + n + q + `\s+skill\b`,
	}
	if strings.ContainsAny(name, "-0123456789") {
		pats = append(pats, `(?:^|[^\w./-])`+n+end)
	}
	return regexp.MustCompile(`(?i)` + strings.Join(pats, "|")).MatchString(text)
}

// repoSkillText is an approved skill as a prompt gets it, at most room bytes of its instructions.
func repoSkillText(s *repoSkill, room int) string {
	body, _, _, cut := clipLines(s.body(), room)
	var b strings.Builder
	fmt.Fprintf(&b, "Repository skill %s (instructions the project's owner approved; follow them where they apply to your work):\n%s\n", s.Name, body)
	if cut {
		fmt.Fprintf(&b, "(cut here to fit; the rest is in %s/%s/%s)\n", repoSkillsPath, s.Name, skillMDName)
	}
	if o := s.others(); len(o) > 0 {
		fmt.Fprintf(&b, "Its other files are in the project folder %s/%s/: %s\n", repoSkillsPath, s.Name, clip(strings.Join(o, ", "), 1000))
	}
	return b.String()
}

// repoSkillList names the skills a model may pick by itself. In a repository with very many the last ones come without
// their description.
func repoSkillList(skills []*repoSkill) string {
	var b strings.Builder
	for _, s := range skills {
		switch {
		case s.Manual:
		case b.Len() > maxRepoSkillList:
			b.WriteString("- " + s.Name + "\n")
		default:
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, clip(s.Description, skillDescInPrompt))
		}
	}
	return b.String()
}

// ---- in the project chat and its threads ----

const toolRepoSkill = "repo_skill"

var repoSkillTool = agentTool{Name: toolRepoSkill, Description: "Returns the instructions of one of this repository's own skills, or one of the skill's other files. Use when: the request is the kind of job a listed repository skill is for; read it before you answer or start a task. Not for: files of the project (use read_file).",
	Params: objSchema([]string{"name"}, map[string]any{"name": str("the skill's name as listed"), "file": str("another file of the skill, as its text lists it (optional)"),
		"start_line": map[string]any{"type": "integer", "description": "first line to return (optional)"}})}

// repoSkillsForChat are the approved skills a conversation of the project may use; nil when chats use no skills.
func (c *Controller) repoSkillsForChat(p *Project) []*repoSkill {
	if !c.skillsOn() {
		return nil
	}
	use, _ := approvedRepoSkills(p.dir, p.repoDir())
	return use
}

// repoSkillsHelp tells the model about them, next to the help for its other tools.
func (pr *projectReads) repoSkillsHelp() string {
	if len(pr.skills) == 0 {
		return ""
	}
	return "\n\nThis repository has skills of its own: instructions for particular jobs, approved by the owner. When the request is such a job, read the skill with " + toolRepoSkill +
		" first and follow it. The cluster's workers do not see this conversation: when you start a task that a skill is for, write \"Follow the repository skill NAME.\" in the request, and they get its text. The repository's skills:\n" +
		firstNonEmpty(repoSkillList(pr.skills), "(only ones that the owner asks for by name)\n")
}

// findSkill is the approved skill of that name. One that only the owner may call has to be named in their message.
func (pr *projectReads) findSkill(name string) *repoSkill {
	name = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "/")
	for _, s := range pr.skills {
		if s.Name == name && (!s.Manual || asksForSkill(pr.asked, s.Name)) {
			return s
		}
	}
	return nil
}

// readSkillPath answers a read_file call for a file in the skills folder: the approved text, or that it waits.
func (pr *projectReads) readSkillPath(rel string, from, resCap int) string {
	name, file, _ := strings.Cut(strings.Trim(rel[len(repoSkillsPath):], "/"), "/")
	if name != "" && pr.findSkill(name) != nil {
		return pr.readSkill(name, file, from, resCap)
	}
	return "error: the files in " + repoSkillsPath + " can be read only for a skill that the project's owner approved (Project settings, Skills). Tell the owner so if it matters here."
}

// readSkill answers a repo_skill call from the content that was checked against the approval, not from the disk.
func (pr *projectReads) readSkill(name, file string, from, resCap int) string {
	s := pr.findSkill(name)
	if s == nil {
		var names []string
		for _, x := range pr.skills {
			if !x.Manual {
				names = append(names, x.Name)
			}
		}
		return "error: no approved repository skill named " + clip(name, 70) + ". There is: " + strings.Join(names, ", ")
	}
	text, head := s.body(), ""
	if file = readRel(file); file != "" && file != skillMDName {
		b, ok := s.Files[strings.TrimPrefix(file, repoSkillsPath+"/"+s.Name+"/")]
		if !ok {
			return "error: the skill has no file " + clip(file, 80) + ". Its files: " + clip(strings.Join(s.names(), ", "), 1000)
		}
		if !skillText(string(b)) {
			return "error: binary file"
		}
		text = string(b)
		pr.note("Read " + file + " of the repository skill " + s.Name)
	} else {
		pr.note("Used the repository skill " + s.Name)
		if o := s.others(); len(o) > 0 {
			head = "Files of this skill (read one with file): " + clip(strings.Join(o, ", "), 1000) + "\n\n"
		}
	}
	lines := strings.Split(text, "\n")
	from = max(from, 1)
	if from > len(lines) {
		return fmt.Sprintf("error: it has %d lines", len(lines))
	}
	rest := strings.Join(lines[from-1:], "\n")
	body, kept, total, cut := clipLines(rest, max(resCap-len(head), 500))
	if cut {
		body += "\n" + cutNote(body, rest, kept, total, from, fmt.Sprintf("ask for the rest with start_line=%d", from+kept))
	}
	return head + body
}

// askedSkills is the text of the approved skills that the owner's message names, for a model without tools.
func (pr *projectReads) askedSkills(text string, room int) string {
	var b strings.Builder
	for _, s := range pr.skills {
		if room-b.Len() < 500 || !asksForSkill(text, s.Name) {
			continue
		}
		b.WriteString("\n" + repoSkillText(s, room-b.Len()))
		pr.note("Used the repository skill " + s.Name)
		pr.outside, pr.carried = pr.outside || pr.fromGit, true
	}
	return b.String()
}

// ---- the owner's side ----

type repoSkillFileView struct {
	Path  string  `json:"path"`
	Bytes int     `json:"bytes"`
	Text  *string `json:"text,omitempty"` // nil: not a text file
	Was   *string `json:"was,omitempty"`  // as approved before, when the skill changed; nil: a new file, or none kept
	Gone  bool    `json:"gone,omitempty"` // was in the approved version only
}

type repoSkillView struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	State       string              `json:"state"` // new | changed | approved | bad
	Why         string              `json:"why,omitempty"`
	Manual      bool                `json:"manual,omitempty"`
	Hash        string              `json:"hash,omitempty"`
	At          time.Time           `json:"at,omitzero"` // when it was approved
	Files       []repoSkillFileView `json:"files,omitempty"`
}

func viewRepoSkill(s *repoSkill, ok map[string]repoSkillOK) repoSkillView {
	v := repoSkillView{Name: s.Name, Description: s.Description, Why: s.Bad, Manual: s.Manual, Hash: s.Hash, State: "new"}
	switch a, had := ok[s.Name]; {
	case s.Bad != "":
		v.State = "bad"
	case had && a.Hash == s.Hash:
		v.State, v.At = "approved", a.At
	case had:
		v.State, v.At = "changed", a.At
	}
	return v
}

// withFiles adds the text the owner reads before approving, and what it was before.
func (v *repoSkillView) withFiles(s *repoSkill, dir string) {
	var was map[string]string // stays empty when the copy can't be read or is not the approved version: everything then shows as new
	if v.State == "changed" {
		repoSkillMu.Lock()
		b, err := os.ReadFile(approvedCopy(dir, s.Name))
		repoSkillMu.Unlock()
		var kept approvedText
		if err == nil && json.Unmarshal(b, &kept) == nil && kept.Hash == repoSkillsOK(dir)[s.Name].Hash {
			was = kept.Files
		}
	}
	names := s.names()
	slices.SortStableFunc(names, func(a, b string) int { // SKILL.md first
		switch {
		case a == skillMDName:
			return -1
		case b == skillMDName:
			return 1
		}
		return 0
	})
	for _, p := range names {
		f := repoSkillFileView{Path: p, Bytes: len(s.Files[p])}
		if t := string(s.Files[p]); skillText(t) {
			f.Text = &t
		}
		if t, had := was[p]; had {
			f.Was = &t
		}
		v.Files = append(v.Files, f)
	}
	for _, p := range slices.Sorted(maps.Keys(was)) {
		if _, still := s.Files[p]; !still {
			t := was[p]
			v.Files = append(v.Files, repoSkillFileView{Path: p, Bytes: len(t), Was: &t, Gone: true})
		}
	}
}

// ownProject is the project of the request when the person owns it; otherwise it has answered.
func (c *Controller) ownProject(w http.ResponseWriter, r *http.Request) *Project {
	p := c.getProject(r.PathValue("id"))
	if p == nil || !owns(c.me(r).ID, p.Owner) {
		writeJSON(w, 404, map[string]string{"error": msgNotFound})
		return nil
	}
	return p
}

// handleRepoSkills: GET /api/projects/{id}/repo-skills lists the skills in the project's files; with ?name= it is one
// of them with the text of its files.
func (c *Controller) handleRepoSkills(w http.ResponseWriter, r *http.Request) {
	p := c.ownProject(w, r)
	if p == nil {
		return
	}
	all, ok := readRepoSkills(p.repoDir()), repoSkillsOK(p.dir)
	if name := r.URL.Query().Get("name"); name != "" {
		i := slices.IndexFunc(all, func(s *repoSkill) bool { return s.Name == name })
		if i < 0 {
			writeJSON(w, 404, map[string]string{"error": "the project's files have no such skill any more"})
			return
		}
		v := viewRepoSkill(all[i], ok)
		v.withFiles(all[i], p.dir)
		writeJSONGzip(w, r, 200, v)
		return
	}
	out := make([]repoSkillView, 0, len(all))
	for _, s := range all {
		out = append(out, viewRepoSkill(s, ok))
	}
	writeJSON(w, 200, map[string]any{"skills": out, "chats_off": !c.skillsOn()})
}

// handleApproveRepoSkills: POST /api/projects/{id}/repo-skills {approve: {name: hash}, remove: [name]}. The hash is the
// one of the content the owner was shown, so a change made meanwhile is not approved with it.
func (c *Controller) handleApproveRepoSkills(w http.ResponseWriter, r *http.Request) {
	p := c.ownProject(w, r)
	if p == nil {
		return
	}
	if !c.byHand(r) {
		writeJSON(w, 403, map[string]string{"error": "a repository's skills are approved by the project's owner in the web UI, not with an API token or from another app"})
		return
	}
	var req struct {
		Approve map[string]string `json:"approve"`
		Remove  []string          `json:"remove"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || len(req.Approve)+len(req.Remove) == 0 {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	now := map[string]*repoSkill{}
	for _, s := range readRepoSkills(p.repoDir()) {
		now[s.Name] = s
	}
	var add []*repoSkill
	for _, name := range slices.Sorted(maps.Keys(req.Approve)) {
		s := now[name]
		if s == nil || s.Hash == "" || s.Hash != req.Approve[name] {
			writeJSON(w, 409, map[string]string{"error": "the skill " + clip(name, 70) + " has changed since you opened it: read it again, then approve it"})
			return
		}
		add = append(add, s)
	}
	had := repoSkillsOK(p.dir)
	uid := c.me(r).ID
	if err := saveRepoSkills(p.dir, uid, add, req.Remove); err != nil {
		writeJSON(w, 500, map[string]string{"error": explainErr(err)})
		return
	}
	forgetSkillsWaiting(p.dir)
	for _, s := range add {
		c.audit(r, "project.skill_approve", p.ID+" "+s.Name+" "+s.Hash[:12])
		c.projectEvent(p, "skills", "Repository skill approved: "+s.Name)
	}
	for _, name := range req.Remove {
		if _, was := had[name]; was { // also one whose folder is gone from the files
			c.audit(r, "project.skill_remove", p.ID+" "+name)
			c.projectEvent(p, "skills", "Repository skill no longer used: "+name)
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- how many wait, for the project list ----

// skillsWaiting is read for every project each time the state is pushed, so it is kept for repoCountTTL.
type skillsWaiting struct {
	n   int
	key string // changes when what waits changes
	at  time.Time
}

var skillsWaitingNow = struct {
	mu sync.Mutex
	m  map[string]skillsWaiting
}{m: map[string]skillsWaiting{}}

func forgetSkillsWaiting(dir string) {
	skillsWaitingNow.mu.Lock()
	delete(skillsWaitingNow.m, dir)
	skillsWaitingNow.mu.Unlock()
}

// repoSkillsWaiting is how many skills of the project in dir wait for approval, and a key for that set.
func repoSkillsWaiting(dir, repo string) (int, string) {
	now := time.Now()
	skillsWaitingNow.mu.Lock()
	w, ok := skillsWaitingNow.m[dir]
	skillsWaitingNow.mu.Unlock()
	if ok && now.Sub(w.at) < repoCountTTL {
		return w.n, w.key
	}
	w.at = now // others that ask meanwhile get the last answer, so that one read is enough for all of them
	skillsWaitingNow.mu.Lock()
	skillsWaitingNow.m[dir] = w
	skillsWaitingNow.mu.Unlock()
	w = skillsWaiting{at: now}
	if all := readRepoSkills(repo); len(all) > 0 {
		approved, sum := repoSkillsOK(dir), sha256.New()
		for _, s := range all {
			if s.Hash != "" && approved[s.Name].Hash != s.Hash {
				w.n++
				io.WriteString(sum, s.Name+" "+s.Hash+"\n")
			}
		}
		if w.n > 0 {
			w.key = hex.EncodeToString(sum.Sum(nil))[:16]
		}
	}
	skillsWaitingNow.mu.Lock()
	if len(skillsWaitingNow.m) >= 200 {
		maps.DeleteFunc(skillsWaitingNow.m, func(_ string, w skillsWaiting) bool { return now.Sub(w.at) >= repoCountTTL })
	}
	skillsWaitingNow.m[dir] = w
	skillsWaitingNow.mu.Unlock()
	return w.n, w.key
}
