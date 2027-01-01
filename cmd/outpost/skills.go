package main

// Skills (docs/chat-and-api.md "Skills"): a folder of instructions with a SKILL.md and optional text files, in the
// same layout as Claude's skills, so one can move either way. A chat sees only each skill's name and description
// and loads the whole text with use_skill when it fits (skills_chat.go). Kinds: built in (embedded, read-only),
// a person's own (private), and shared (an admin's own skill marked for everyone). Every save is a new version;
// the last maxSkillVersions are kept. Nothing in a skill runs by itself: a script in one is text the model may read
// and hand to Run code, which keeps its own sandbox rules.
//
// Storage: <data>/skills/index.json (metadata) and <data>/skills/<id>/v<N>.json (the files of one version).
// skillStore.mu is a leaf lock: nothing else is locked while it is held.

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxSkillsPerOwner = 50
	maxSkillMD        = 32 << 10  // SKILL.md
	maxSkillExtra     = 20        // files besides SKILL.md
	maxSkillFile      = 100 << 10 // one extra file
	maxSkillTotal     = 256 << 10 // all files of one version
	maxSkillDesc      = 1024
	maxSkillVersions  = 10
	skillMDName       = "SKILL.md"
	builtinSkillID    = "builtin-"
)

var (
	skillNameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	skillSegRe     = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	skillFMKeyRe   = regexp.MustCompile(`^([A-Za-z0-9_-]+):\s*(.*)$`)
	skillToolNames = []string{toolMakeImage, toolMake3D} // the only tools a skill may unlock (allowed-tools)
)

// Skill is the metadata of one skill; the files of each version are stored apart.
type Skill struct {
	ID          string         `json:"id"`
	Owner       string         `json:"owner,omitempty"` // user id; empty for built-in skills
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Tools       []string       `json:"tools,omitempty"` // allowed-tools of the current version, from skillToolNames
	Shared      bool           `json:"shared,omitempty"`
	Builtin     bool           `json:"builtin,omitempty"`
	Versions    []SkillVersion `json:"versions"` // oldest first; the last is current
	Created     time.Time      `json:"created"`
	Updated     time.Time      `json:"updated"`
}

// SkillVersion describes one saved version.
type SkillVersion struct {
	N       int       `json:"n"`
	Created time.Time `json:"created"`
	Source  string    `json:"source,omitempty"` // "written by hand", "made in chat “…”", "uploaded", "duplicated from …"
	Files   int       `json:"files"`
	Bytes   int       `json:"bytes"`
	Outside bool      `json:"outside,omitempty"` // uploaded, or saved from an answer that read outside text: chats that load it count as tainted
}

func (s *Skill) current() SkillVersion {
	if len(s.Versions) == 0 {
		return SkillVersion{}
	}
	return s.Versions[len(s.Versions)-1]
}

func (s *Skill) clone() *Skill {
	x := *s
	x.Tools = slices.Clone(s.Tools)
	x.Versions = slices.Clone(s.Versions)
	return &x
}

// skillMeta is what SKILL.md's front matter says.
type skillMeta struct {
	Name, Description string
	Tools             []string
}

// ---- SKILL.md front matter ----

// parseFrontMatter reads the YAML-like block between the first two "---" lines: "key: value" pairs, quoted values,
// values folded over indented lines (">" and "|" included) and "- item" lists. It is not a YAML parser; it reads what
// skill files use. body is the text after the block.
func parseFrontMatter(md string) (fields map[string]string, lists map[string][]string, body string, ok bool) {
	s := strings.ReplaceAll(strings.TrimPrefix(md, "\ufeff"), "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, nil, s, false
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, nil, s, false
	}
	fields, lists = map[string]string{}, map[string][]string{}
	key := ""
	for _, ln := range lines[1:end] {
		if strings.TrimSpace(ln) == "" || strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue
		}
		if ln[0] != ' ' && ln[0] != '\t' {
			m := skillFMKeyRe.FindStringSubmatch(ln)
			if m == nil {
				key = ""
				continue
			}
			key = strings.ToLower(m[1])
			v := strings.TrimSpace(m[2])
			if v == ">" || v == "|" || v == ">-" || v == "|-" {
				v = ""
			}
			if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
				for _, it := range strings.Split(v[1:len(v)-1], ",") {
					if it = unquoteFM(strings.TrimSpace(it)); it != "" {
						lists[key] = append(lists[key], it)
					}
				}
				continue
			}
			fields[key] = unquoteFM(v)
			continue
		}
		if key == "" {
			continue
		}
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "- ") || t == "-" {
			if it := unquoteFM(strings.TrimSpace(strings.TrimPrefix(t, "-"))); it != "" {
				lists[key] = append(lists[key], it)
			}
			continue
		}
		fields[key] = strings.TrimSpace(fields[key] + " " + unquoteFM(t))
	}
	return fields, lists, strings.Join(lines[end+1:], "\n"), true
}

func unquoteFM(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		double := v[0] == '"'
		v = v[1 : len(v)-1]
		if double {
			v = strings.ReplaceAll(v, `\"`, `"`)
		} else {
			v = strings.ReplaceAll(v, "''", "'") // how YAML writes a quote inside single quotes
		}
	}
	return strings.TrimSpace(v)
}

// skillMetaOf reads SKILL.md: name and description are required; allowed-tools keeps only known names and
// reports the rest as warnings.
func skillMetaOf(md string) (skillMeta, []string, error) {
	f, l, _, ok := parseFrontMatter(md)
	if !ok {
		return skillMeta{}, nil, fmt.Errorf("SKILL.md must start with a front matter block: a line ---, then name: and description:, then ---")
	}
	m := skillMeta{Name: strings.TrimSpace(f["name"]), Description: strings.Join(strings.Fields(f["description"]), " ")}
	switch {
	case m.Name == "":
		return m, nil, fmt.Errorf("SKILL.md has no name: in its front matter")
	case !skillNameRe.MatchString(m.Name):
		return m, nil, fmt.Errorf("the name %q must be lower-case letters, digits and dashes, at most 64 characters, starting with a letter or digit", clip(m.Name, 70))
	case m.Description == "":
		return m, nil, fmt.Errorf("SKILL.md has no description: in its front matter (say when to use the skill)")
	case utf8.RuneCountInString(m.Description) > maxSkillDesc:
		return m, nil, fmt.Errorf("the description is longer than %d characters", maxSkillDesc)
	}
	var tools []string
	if v := strings.Trim(f["allowed-tools"], "[] "); v != "" {
		tools = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
	}
	tools = append(tools, l["allowed-tools"]...)
	var warn []string
	for _, t := range tools {
		t = strings.TrimSpace(t)
		switch {
		case slices.Contains(skillToolNames, t):
			if !slices.Contains(m.Tools, t) {
				m.Tools = append(m.Tools, t)
			}
		case t != "":
			warn = append(warn, fmt.Sprintf("allowed-tools: %s is not a tool Outpost has (only %s); it is ignored", clip(t, 40), strings.Join(skillToolNames, ", ")))
		}
	}
	return m, warn, nil
}

// setSkillName rewrites the name: line of SKILL.md's front matter (or adds it).
func setSkillName(md, name string) string {
	s := strings.ReplaceAll(strings.TrimPrefix(md, "\ufeff"), "\r\n", "\n") // Windows editors put a byte order mark first
	lines := strings.Split(s, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "---\nname: " + name + "\n---\n" + s
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			lines = slices.Insert(lines, 1, "name: "+name)
			return strings.Join(lines, "\n")
		}
		if m := skillFMKeyRe.FindStringSubmatch(lines[i]); m != nil && strings.EqualFold(m[1], "name") {
			lines[i] = "name: " + name
			return strings.Join(lines, "\n")
		}
	}
	return s
}

// ---- files ----

// cleanSkillPath checks one file path inside a skill: relative, at most 3 levels, plain segment names.
func cleanSkillPath(p string) (string, error) {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if p == "" || strings.HasPrefix(p, "/") || len(p) > 200 {
		return "", fmt.Errorf("bad file name %q", clip(p, 60))
	}
	segs := strings.Split(p, "/")
	if len(segs) > 3 {
		return "", fmt.Errorf("%s: folders go at most 2 deep", clip(p, 60))
	}
	for _, s := range segs {
		if !skillSegRe.MatchString(s) || s == "." || s == ".." || strings.Trim(s, ".") == "" {
			return "", fmt.Errorf("bad file name %q: use letters, digits, dot, dash and underscore", clip(p, 60))
		}
	}
	return path.Clean(p), nil
}

func skillText(b string) bool { return utf8.ValidString(b) && !strings.ContainsRune(b, 0) }

// checkSkillFiles validates one version's files and reads SKILL.md's front matter.
func checkSkillFiles(files map[string]string) (map[string]string, skillMeta, []string, error) {
	out := map[string]string{}
	total, extra := 0, 0
	for p, body := range files {
		cp, err := cleanSkillPath(p)
		if err != nil {
			return nil, skillMeta{}, nil, err
		}
		if strings.EqualFold(cp, skillMDName) {
			cp = skillMDName
		} else {
			extra++
		}
		if _, dup := out[cp]; dup {
			return nil, skillMeta{}, nil, fmt.Errorf("%s is listed twice", cp)
		}
		if !skillText(body) {
			return nil, skillMeta{}, nil, fmt.Errorf("%s is not a text file; skills hold text only", cp)
		}
		limit := maxSkillFile
		if cp == skillMDName {
			limit = maxSkillMD
		}
		if len(body) > limit {
			return nil, skillMeta{}, nil, fmt.Errorf("%s is larger than %d KB", cp, limit>>10)
		}
		total += len(body)
		out[cp] = body
	}
	if extra > maxSkillExtra {
		return nil, skillMeta{}, nil, fmt.Errorf("a skill holds at most %d files besides SKILL.md", maxSkillExtra)
	}
	if total > maxSkillTotal {
		return nil, skillMeta{}, nil, fmt.Errorf("the files add up to more than %d KB", maxSkillTotal>>10)
	}
	md, ok := out[skillMDName]
	if !ok {
		return nil, skillMeta{}, nil, fmt.Errorf("a skill needs a SKILL.md")
	}
	m, warn, err := skillMetaOf(md)
	if err != nil {
		return nil, m, nil, err
	}
	if builtinSkillByName(m.Name) != nil {
		return nil, m, nil, fmt.Errorf("%s is the name of a built-in skill; pick another name (Duplicate makes an editable copy)", m.Name)
	}
	return out, m, warn, nil
}

func skillFileList(files map[string]string) []string {
	var out []string
	for p := range files {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { // SKILL.md first, then by path
		if (out[i] == skillMDName) != (out[j] == skillMDName) {
			return out[i] == skillMDName
		}
		return out[i] < out[j]
	})
	return out
}

func skillBytes(files map[string]string) int {
	n := 0
	for _, b := range files {
		n += len(b)
	}
	return n
}

// ---- built-in skills ----

//go:embed skills_builtin
var builtinSkillFS embed.FS

type builtinSkill struct {
	skill *Skill
	files map[string]string
}

var builtinSkills = sync.OnceValue(func() []builtinSkill {
	var out []builtinSkill
	dirs, _ := fs.ReadDir(builtinSkillFS, "skills_builtin")
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files := map[string]string{}
		root := "skills_builtin/" + d.Name()
		fs.WalkDir(builtinSkillFS, root, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				b, _ := builtinSkillFS.ReadFile(p)
				files[strings.TrimPrefix(p, root+"/")] = string(b)
			}
			return nil
		})
		m, _, err := skillMetaOf(files[skillMDName])
		if err != nil {
			panic("built-in skill " + d.Name() + ": " + err.Error()) // caught by TestBuiltinSkillsParse
		}
		out = append(out, builtinSkill{files: files, skill: &Skill{ID: builtinSkillID + m.Name, Name: m.Name, Description: m.Description, Tools: m.Tools, Builtin: true,
			Versions: []SkillVersion{{N: 1, Source: "Comes with Outpost", Files: len(files), Bytes: skillBytes(files)}}}})
	}
	return out
})

func builtinSkillByName(name string) *builtinSkill {
	for i, b := range builtinSkills() {
		if b.skill.Name == name {
			return &builtinSkills()[i]
		}
	}
	return nil
}

func builtinSkillByID(id string) *builtinSkill {
	if !strings.HasPrefix(id, builtinSkillID) {
		return nil
	}
	return builtinSkillByName(strings.TrimPrefix(id, builtinSkillID))
}

// ---- store ----

type skillStore struct {
	mu     sync.Mutex
	dir    string
	list   []*Skill
	loaded bool
}

var skillsDB skillStore

func (c *Controller) skillDB() *skillStore {
	s := &skillsDB
	s.mu.Lock()
	defer s.mu.Unlock()
	d := filepath.Join(c.dataDir, "skills")
	if !s.loaded || s.dir != d { // tests use several data folders
		s.dir, s.list, s.loaded = d, nil, true
		p := filepath.Join(d, "index.json")
		_ = c.loadList("skills", p, "The version files of each skill are still there.", decodeList(&s.list))
	}
	return s
}

func (s *skillStore) saveLocked() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s.list, "", "  ")
	return writeFileAtomicTwice(filepath.Join(s.dir, "index.json"), b, 0o600)
}

func (s *skillStore) findLocked(id string) *Skill {
	for _, x := range s.list {
		if x.ID == id {
			return x
		}
	}
	return nil
}

type skillVersionFile struct {
	N       int               `json:"n"`
	Created time.Time         `json:"created"`
	Source  string            `json:"source,omitempty"`
	Files   map[string]string `json:"files"`
}

func (s *skillStore) versionPath(id string, n int) string {
	return filepath.Join(s.dir, id, fmt.Sprintf("v%d.json", n))
}

// skillOwner reports who owns a stored skill (for the route gate); built-in skills have no owner.
func (c *Controller) skillOwner(id string) (string, bool) {
	s := c.skillDB()
	s.mu.Lock()
	defer s.mu.Unlock()
	if x := s.findLocked(id); x != nil {
		return x.Owner, true
	}
	return "", false
}

// visibleSkill reports whether uid may read and use x: built in, their own, or shared.
func visibleSkill(uid string, x *Skill) bool {
	return x.Builtin || x.Shared || owns(uid, x.Owner)
}

// skillAs is a copy of x as uid may see it. Of somebody else's skill that is the current version only: its owner may have
// taken something out before sharing it, and where a version came from can name one of their private chats.
func skillAs(uid string, x *Skill) *Skill {
	s := x.clone()
	if x.Builtin || owns(uid, x.Owner) || len(s.Versions) == 0 {
		return s
	}
	v := s.current()
	src := ""
	for _, how := range []string{"made in chat", "written by hand", "edited by hand", "uploaded", "duplicated", "renamed", "restored"} {
		if strings.HasPrefix(v.Source, how) {
			src = how
		}
	}
	v.Source = src
	s.Versions = []SkillVersion{v}
	return s
}

// skillsFor lists every skill uid can see: built in first, then their own, then shared, each by name.
func (c *Controller) skillsFor(uid string) []*Skill {
	var out []*Skill
	for _, b := range builtinSkills() {
		out = append(out, b.skill.clone())
	}
	s := c.skillDB()
	s.mu.Lock()
	var own, shared []*Skill
	for _, x := range s.list {
		switch {
		case owns(uid, x.Owner):
			own = append(own, x.clone())
		case x.Shared:
			shared = append(shared, skillAs(uid, x))
		}
	}
	s.mu.Unlock()
	byName := func(a []*Skill) { sort.Slice(a, func(i, j int) bool { return a[i].Name < a[j].Name }) }
	byName(own)
	byName(shared)
	return append(append(out, own...), shared...)
}

// skillFor returns a skill uid may see, or nil.
func (c *Controller) skillFor(uid, id string) *Skill {
	if b := builtinSkillByID(id); b != nil {
		return b.skill.clone()
	}
	s := c.skillDB()
	s.mu.Lock()
	defer s.mu.Unlock()
	if x := s.findLocked(id); x != nil && visibleSkill(uid, x) {
		return skillAs(uid, x)
	}
	return nil
}

// skillFiles returns the files of version n (0 = current) of a skill uid may see. Older versions are for its owner only.
func (c *Controller) skillFiles(uid, id string, n int) (map[string]string, SkillVersion, error) {
	if b := builtinSkillByID(id); b != nil {
		if n > 1 {
			return nil, SkillVersion{}, fmt.Errorf("no such version")
		}
		return maps.Clone(b.files), b.skill.current(), nil
	}
	x := c.skillFor(uid, id)
	if x == nil {
		return nil, SkillVersion{}, errSkillNotFound
	}
	v := x.current()
	if n > 0 {
		i := slices.IndexFunc(x.Versions, func(v SkillVersion) bool { return v.N == n })
		if i < 0 && !owns(uid, x.Owner) {
			return nil, SkillVersion{}, fmt.Errorf("only the current version of a shared skill can be read")
		}
		if i < 0 {
			return nil, SkillVersion{}, fmt.Errorf("no such version (the last %d are kept)", maxSkillVersions)
		}
		v = x.Versions[i]
	}
	s := c.skillDB()
	s.mu.Lock() // a save that trims old versions removes their files under this lock
	b, err := os.ReadFile(s.versionPath(id, v.N))
	s.mu.Unlock()
	if err != nil {
		return nil, v, fmt.Errorf("could not read the skill's files: %v", err)
	}
	var f skillVersionFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, v, fmt.Errorf("the skill's files are damaged: %v", err)
	}
	return f.Files, v, nil
}

var (
	errSkillNotFound = fmt.Errorf("no such skill")
	errSkillNotYours = fmt.Errorf("only the skill's owner can change it; Duplicate makes a copy you can edit")
)

type skillErr struct {
	code int
	err  error
}

func (e *skillErr) Error() string { return e.err.Error() }
func (e *skillErr) Unwrap() error { return e.err }

// skillCode is the HTTP status for an error from the functions below.
func skillCode(err error) int {
	if e, ok := err.(*skillErr); ok {
		return e.code
	}
	switch err {
	case errSkillNotFound:
		return 404
	case errSkillNotYours:
		return 403
	}
	return 400
}

// saveSkillVersion stores files as a new skill (id "") or as the next version of uid's own skill id.
// It returns the skill and front-matter warnings.
func (c *Controller) saveSkillVersion(uid, id string, files map[string]string, source string, outside bool) (*Skill, []string, error) {
	return c.saveSkill(uid, id, newID("skill"), files, source, outside)
}

// saveSkill is saveSkillVersion for a caller that has to know the id of a new skill beforehand.
func (c *Controller) saveSkill(uid, id, newID string, files map[string]string, source string, outside bool) (*Skill, []string, error) {
	files, m, warn, err := checkSkillFiles(files)
	if err != nil {
		return nil, nil, err
	}
	s := c.skillDB()
	s.mu.Lock()
	defer s.mu.Unlock()
	var x *Skill
	if id != "" {
		if x = s.findLocked(id); x == nil {
			return nil, nil, errSkillNotFound
		}
		if !owns(uid, x.Owner) {
			return nil, nil, errSkillNotYours
		}
	}
	n := 0
	for _, o := range s.list {
		if owns(uid, o.Owner) {
			n++
			if o.Name == m.Name && o != x {
				return nil, nil, &skillErr{409, fmt.Errorf("you already have a skill named %s", m.Name)}
			}
		}
	}
	now := time.Now()
	isNew := x == nil
	if isNew {
		if n >= maxSkillsPerOwner {
			return nil, nil, fmt.Errorf("you have %d skills, the most there can be; delete some first", maxSkillsPerOwner)
		}
		x = &Skill{ID: newID, Owner: uid, Created: now}
	}
	ver := SkillVersion{N: x.current().N + 1, Created: now, Source: clip(source, 120), Files: len(files), Bytes: skillBytes(files), Outside: outside}
	b, _ := json.Marshal(skillVersionFile{N: ver.N, Created: now, Source: ver.Source, Files: files})
	if err := os.MkdirAll(filepath.Join(s.dir, x.ID), 0o700); err != nil {
		return nil, nil, err
	}
	if err := writeFileAtomic(s.versionPath(x.ID, ver.N), b, 0o600); err != nil {
		return nil, nil, err
	}
	old := x.clone()
	x.Name, x.Description, x.Tools, x.Updated = m.Name, m.Description, m.Tools, now
	x.Versions = append(x.Versions, ver)
	var drop []int
	for len(x.Versions) > maxSkillVersions {
		drop = append(drop, x.Versions[0].N)
		x.Versions = x.Versions[1:]
	}
	if isNew {
		s.list = append(s.list, x)
	}
	if err := s.saveLocked(); err != nil {
		if isNew {
			s.list = s.list[:len(s.list)-1]
		} else {
			*x = *old
		}
		os.Remove(s.versionPath(x.ID, ver.N))
		return nil, nil, err
	}
	for _, n := range drop {
		os.Remove(s.versionPath(x.ID, n))
	}
	return x.clone(), warn, nil
}

// ownSkillByName finds uid's own skill with that name.
func (c *Controller) ownSkillByName(uid, name string) *Skill {
	s := c.skillDB()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.list {
		if owns(uid, x.Owner) && x.Name == name {
			return x.clone()
		}
	}
	return nil
}

// deleteSkill removes uid's own skill and its files.
func (c *Controller) deleteSkill(uid, id string) error {
	s := c.skillDB()
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.list, func(x *Skill) bool { return x.ID == id })
	if i < 0 {
		return errSkillNotFound
	}
	if !owns(uid, s.list[i].Owner) {
		return errSkillNotYours
	}
	gone := s.list[i]
	s.list = slices.Delete(s.list, i, i+1)
	if err := s.saveLocked(); err != nil {
		s.list = slices.Insert(s.list, i, gone)
		return err
	}
	if filepath.Base(id) == id && id != "" && id != "." && id != ".." {
		os.RemoveAll(filepath.Join(s.dir, id))
	}
	return nil
}

// unshareSkillsOf ends the sharing of every skill the person shared with everyone. Called when they stop being
// an admin: the right is checked when a skill is shared, and its owner can go on publishing new versions.
func (c *Controller) unshareSkillsOf(uid string) {
	s := c.skillDB()
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, x := range s.list {
		if x.Shared && owns(uid, x.Owner) {
			x.Shared, changed = false, true
		}
	}
	if changed {
		s.saveLocked()
	}
}

// setSkillShared marks an admin's own skill as shared with everyone (or not).
func (c *Controller) setSkillShared(uid string, admin bool, id string, on bool) error {
	if !admin {
		return &skillErr{403, fmt.Errorf("only an admin can share a skill with everyone")}
	}
	s := c.skillDB()
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.findLocked(id)
	if x == nil {
		return errSkillNotFound
	}
	if !owns(uid, x.Owner) {
		return errSkillNotYours
	}
	was := x.Shared
	x.Shared = on
	if err := s.saveLocked(); err != nil {
		x.Shared = was
		return err
	}
	return nil
}

// freeSkillName returns base, or base-2, base-3 … when uid already has a skill named that.
func (c *Controller) freeSkillName(uid, base string) string {
	if len(base) > 58 {
		base = strings.TrimRight(base[:58], "-")
	}
	name := base
	for i := 2; c.ownSkillByName(uid, name) != nil || builtinSkillByName(name) != nil; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// duplicateSkill copies the current version of a skill uid can see into a new skill of their own.
func (c *Controller) duplicateSkill(uid, id string) (*Skill, error) {
	x := c.skillFor(uid, id)
	if x == nil {
		return nil, errSkillNotFound
	}
	files, _, err := c.skillFiles(uid, id, 0)
	if err != nil {
		return nil, err
	}
	name := c.freeSkillName(uid, x.Name+"-copy")
	files[skillMDName] = setSkillName(files[skillMDName], name)
	out, _, err := c.saveSkillVersion(uid, "", files, "duplicated from "+x.Name, x.current().Outside)
	return out, err
}

// ---- per person: which skills are off ----

func (c *Controller) skillsOff(uid string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		return slices.Clone(u.Prefs.SkillsOff)
	}
	return slices.Clone(c.settings.SkillsOff)
}

func (c *Controller) setSkillOff(uid, id string, off bool) {
	known := map[string]bool{id: true}
	for _, x := range c.skillsFor(uid) { // before c.mu: skillsFor takes the skill store's lock
		known[x.ID] = true
	}
	defer c.prefsSavedNow()
	c.mu.Lock()
	defer c.mu.Unlock()
	edit := func(l []string) []string {
		l = slices.DeleteFunc(l, func(s string) bool { return s == id })
		if off {
			l = append(l, id)
		}
		if len(l) > 2*maxSkillsPerOwner { // drop ids of skills that no longer exist
			l = slices.DeleteFunc(l, func(x string) bool { return !known[x] })
		}
		return l
	}
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		u.Prefs.SkillsOff = edit(u.Prefs.SkillsOff)
		c.saveUsersLocked()
		return
	}
	c.settings.SkillsOff = edit(c.settings.SkillsOff)
	c.saveSettingsKeptLocked()
}

func (c *Controller) skillsOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.settings.ChatSkillsOff
}

// enabledSkills are the skills uid can see and has not turned off.
func (c *Controller) enabledSkills(uid string) []*Skill {
	off := c.skillsOff(uid)
	return slices.DeleteFunc(c.skillsFor(uid), func(x *Skill) bool { return slices.Contains(off, x.ID) })
}
