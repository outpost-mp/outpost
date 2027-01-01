// Package importer reads what other AI apps let people take away: the data exports of Claude, ChatGPT and others, and
// the settings files of apps and coding tools. It only reads. Everything in these files is outside content: nothing
// here runs, fetches or connects to anything, and keys found in a setup are left out of what it returns.
//
// Most of these formats are not documented by the companies and change without notice, so every reader takes what it
// knows, skips what it does not, and says in Notes what was left out.
package importer

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits. An export is as large as somebody's history, so chats are read one at a time and never held together.
const (
	MaxZipEntries = 200_000
	maxJSONFile   = 4 << 30  // one file of chats, unpacked
	maxElem       = 64 << 20 // one chat, or one file that is read whole
	maxSmall      = 4 << 20  // a settings file
	MaxChats      = 10_000
	maxProjects   = 200
	maxDocs       = 200
	maxDoc        = 5 << 20
	maxDocsTotal  = 64 << 20 // documents of all projects together, which are held in memory
	maxTotal      = 8 << 30  // everything that is read of one import, unpacked
	maxZipList    = 32 << 20 // the list of a zip's entries, which is held in memory
	maxKey        = 200
	maxTitle      = 120
	maxMsg        = 200_000 // characters of one message
	maxMsgs       = 5_000
	maxChat       = 8 << 20 // text of one chat
	maxInstr      = 100_000
	maxFacts      = 1_000
	maxSkills     = 50
	maxSkillFiles = 21
	maxSkillFile  = 100 << 10
	maxSkillTotal = 256 << 10 // as skills.go
	maxServers    = 100
	maxNotes      = 30
)

// File is one file somebody gave, or one entry of a zip.
type File struct {
	Path string // with forward slashes
	Size int64
	Open func() (io.ReadCloser, error)
}

func (f *File) base() string { return path.Base(f.Path) }

// Text is a block of instructions.
type Text struct {
	Source string `json:"source"` // the app, for people
	Label  string `json:"label"`  // which part of it
	Text   string `json:"text"`
}

// Fact is one thing another app remembered. Project is the key of the project it belongs to, "" for everywhere.
type Fact struct {
	Text    string `json:"text"`
	Project string `json:"project,omitempty"`
}

type Doc struct {
	Name string
	Text string
}

type Project struct {
	Key          string
	Source       string
	Name         string
	Instructions string
	Docs         []Doc
}

// Msg is one message; Role is "user" or "assistant".
type Msg struct {
	Role string
	Text string
	At   time.Time
}

type Chat struct {
	Key      string // stays the same from one export to the next
	Source   string
	Title    string
	Created  time.Time
	Updated  time.Time
	Messages []Msg
}

type Skill struct {
	Path  string // its folder
	Files map[string]string
}

// Server is an MCP server set up in another app. Values of keys are never kept, only the names.
type Server struct {
	Name    string   `json:"name"`
	URL     string   `json:"url,omitempty"`
	Command string   `json:"command,omitempty"` // for a program: its command line, keys left out
	Setup   string   `json:"setup,omitempty"`   // the same as text for the form that adds a program
	Needs   []string `json:"needs,omitempty"`   // names of the headers or settings it was given
	From    string   `json:"from"`              // the file
}

// Found is what a set of files holds. Chats are counted here and read with EachChat.
type Found struct {
	Sources      []string
	Instructions []Text
	Facts        []Fact
	Projects     []Project
	Skills       []Skill
	Servers      []Server
	Notes        []string
}

func (f *Found) source(s string) {
	if !slices.Contains(f.Sources, s) {
		f.Sources = append(f.Sources, s)
	}
}

func (f *Found) note(format string, a ...any) {
	if s := fmt.Sprintf(format, a...); len(f.Notes) < maxNotes && !slices.Contains(f.Notes, s) {
		f.Notes = append(f.Notes, s)
	}
}

// Options are what the reader needs from its caller.
type Options struct {
	HTMLText func(string) string // HTML to plain text (Gemini's answers are HTML)
}

// Unzip lists the entries of a zip as files. Nothing is unpacked to disk, so a name can do no harm.
func Unzip(ra io.ReaderAt, size int64) ([]File, error) {
	list := &listReader{ra: ra, left: maxZipList}
	zr, err := zip.NewReader(list, size)
	if list.left < 0 {
		return nil, fmt.Errorf("the zip has more than %d files", MaxZipEntries)
	}
	list.read = true
	if err != nil {
		return nil, fmt.Errorf("the zip cannot be read: %v", err)
	}
	if len(zr.File) > MaxZipEntries {
		return nil, fmt.Errorf("the zip has more than %d files", MaxZipEntries)
	}
	var out []File
	for _, z := range zr.File {
		if !z.Mode().IsRegular() {
			continue
		}
		out = append(out, File{Path: cleanPath(z.Name), Size: int64(min(z.UncompressedSize64, 1<<62)), Open: z.Open})
	}
	return out, nil
}

// listReader stops a zip whose list of entries would fill the memory: the count it gives for them is only a claim.
type listReader struct {
	ra   io.ReaderAt
	left int64
	read bool // the list is read; the entries themselves have their own limits
}

func (l *listReader) ReadAt(p []byte, off int64) (int, error) {
	if !l.read {
		if l.left -= int64(len(p)); l.left < 0 {
			return 0, errTooBig
		}
	}
	return l.ra.ReadAt(p, off)
}

func cleanPath(p string) string {
	return strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.ToValidUTF8(p, "_"), "\\", "/")), "/")
}

// New makes a File from a name somebody's browser sent.
func New(name string, size int64, open func() (io.ReadCloser, error)) File {
	return File{Path: cleanPath(name), Size: size, Open: open}
}

var errTooBig = errors.New("too large")

// readSmall reads a whole file of at most max bytes.
func (f *File) readSmall(max int64) ([]byte, error) {
	if f.Size > max {
		return nil, errTooBig
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, max+1)) // the size in a zip's list is only a claim
	if err == nil && int64(len(b)) > max {
		err = errTooBig
	}
	return b, err
}

func (f *File) readText(max int64) (string, error) {
	b, err := f.readSmall(max)
	if err != nil {
		return "", err
	}
	s := strings.TrimPrefix(string(b), "\ufeff")
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", errors.New("not a text file")
	}
	return strings.ReplaceAll(s, "\r\n", "\n"), nil
}

// Scan reads everything but the chats, and calls chat for each chat, one at a time. chat may be nil. It stops when ctx
// ends or chat answers an error, and answers that error.
func Scan(ctx context.Context, files []File, opt Options, chat func(*Chat) error) (found *Found, err error) {
	defer recovered(&err)
	s := &scan{ctx: ctx, opt: opt, chat: chat, seen: map[string]bool{}}
	files = s.guarded(files)
	for i := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.file(&files[i]); err != nil {
			return nil, err
		}
	}
	s.skills(files)
	s.leftOut(files)
	if s.read > maxTotal {
		s.found.note("The files are more than can be read at once, so what comes last is left out. Add them in parts.")
	}
	return &s.found, ctx.Err()
}

// recovered turns a fault in a reader into an error: one odd file must not end the controller.
func recovered(err *error) {
	if p := recover(); p != nil {
		*err = fmt.Errorf("a file could not be read: %v", p)
	}
}

// guarded are the same files, which stop when ctx ends or when maxTotal was read of all of them together.
func (s *scan) guarded(files []File) []File {
	out := slices.Clone(files)
	for i := range out {
		open := out[i].Open
		out[i].Open = func() (io.ReadCloser, error) {
			rc, err := open()
			if err != nil {
				return nil, err
			}
			return &guard{rc, s}, nil
		}
	}
	return out
}

type guard struct {
	io.ReadCloser
	s *scan
}

func (g *guard) Read(p []byte) (int, error) {
	if err := g.s.ctx.Err(); err != nil {
		return 0, err
	}
	if g.s.read > maxTotal {
		return 0, errTooBig
	}
	n, err := g.ReadCloser.Read(p)
	g.s.read += int64(n)
	return n, err
}

// EachChat reads only the chats.
func EachChat(ctx context.Context, files []File, opt Options, chat func(*Chat) error) (err error) {
	defer recovered(&err)
	s := &scan{ctx: ctx, opt: opt, chat: chat, seen: map[string]bool{}, only: true}
	files = s.guarded(files)
	for i := range files {
		if err := s.chats(&files[i]); err != nil {
			return err
		}
	}
	return nil
}

type scan struct {
	ctx   context.Context
	opt   Options
	chat  func(*Chat) error
	found Found
	seen  map[string]bool // keys of chats and projects
	n     int             // chats
	docs  int             // bytes of documents and instructions of projects
	read  int64           // bytes read of all files
	only  bool            // only the chats
}

// ignored are folders of copies and caches, which are not the person's own settings.
var ignored = regexp.MustCompile(`(^|/)(node_modules|__MACOSX|\.git|plugins|cache|shell-snapshots|file-history)/`)

func (s *scan) file(f *File) error {
	if ignored.MatchString(f.Path) {
		return nil
	}
	if err := s.chats(f); err != nil {
		return err
	}
	s.settings(f)
	return nil
}

// emit hands over one chat.
func (s *scan) emit(c *Chat) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	c.Key = shortKey(c.Key)
	var cut bool
	if c.Messages, cut = tidyMessages(c.Messages); cut {
		s.found.note("Very long chats are cut: at most %d messages and %d MB of text come over.", maxMsgs, maxChat>>20)
	}
	if len(c.Messages) == 0 || s.seen["c:"+c.Key] {
		return nil
	}
	if s.n >= MaxChats {
		s.found.note("Only the first %d chats are read.", MaxChats)
		return nil
	}
	s.seen["c:"+c.Key] = true
	s.n++
	s.found.source(c.Source)
	first, last := c.Messages[0].At, c.Messages[len(c.Messages)-1].At
	if c.Created.IsZero() {
		c.Created = first
	}
	if c.Updated.IsZero() {
		c.Updated = last
	}
	if c.Updated.Before(c.Created) {
		c.Updated = c.Created
	}
	if now := time.Now(); c.Updated.After(now) { // it would stay at the top of every list
		c.Created, c.Updated = earlier(c.Created, now), now
	}
	c.Title = oneLine(c.Title, maxTitle)
	if c.Title == "" {
		c.Title = oneLine(c.Messages[0].Text, 60)
	}
	if s.chat == nil {
		return nil
	}
	return s.chat(c)
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// shortKey keeps an id from another app, which can be any text, from being a large one.
func shortKey(k string) string {
	if len(k) <= maxKey {
		return strings.ToValidUTF8(k, "_")
	}
	return fmt.Sprintf("long:%x", sha256.Sum256([]byte(k)))
}

// tidyMessages drops empty messages and joins neighbours of the same side: other apps split one answer at each tool use.
// cut says that something was left out because the chat is too long.
func tidyMessages(in []Msg) (out []Msg, cut bool) {
	var text strings.Builder // of the last message in out
	total := 0
	end := func() {
		if n := len(out); n > 0 {
			out[n-1].Text = clip(text.String(), maxMsg)
		}
	}
	for _, m := range in {
		m.Text = clip(strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(m.Text, "\x00", ""), "\ufffd")), maxMsg)
		if m.Text == "" {
			continue
		}
		same := len(out) > 0 && out[len(out)-1].Role == m.Role
		if same && text.Len() > 4*maxMsg { // full, whatever its characters
			continue
		}
		if total += len(m.Text); total > maxChat || !same && len(out) == maxMsgs {
			cut = true
			break
		}
		if same {
			text.WriteString("\n\n" + m.Text)
			continue
		}
		end()
		text.Reset()
		text.WriteString(m.Text)
		out = append(out, m)
	}
	end()
	return out, cut
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

func oneLine(s string, max int) string { return clip(strings.Join(strings.Fields(s), " "), max) }

func (s *scan) instructions(source, label, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	for _, t := range s.found.Instructions {
		if t.Text == text {
			return
		}
	}
	if len(s.found.Instructions) == 50 {
		s.found.note("Only the first 50 instruction texts are read.")
		return
	}
	s.found.source(source)
	s.found.Instructions = append(s.found.Instructions, Text{source, label, clip(text, maxInstr)})
}

var (
	bulletRE  = regexp.MustCompile(`^(?:[-*•]|\d{1,3}[.)])\s+`)
	headingRE = regexp.MustCompile(`^(?:#{1,6}\s.*|\*\*[^*]+\*\*:?)$`)
	dateRE    = regexp.MustCompile(`^\[(?:\d{4}-\d{2}-\d{2}|unknown)\]\s*-?\s*`)
	sentence  = regexp.MustCompile(`[.!?]["')]?\s+`)
)

const maxFact = 300 // as memory.go

// Facts cuts a text about a person into facts that fit Outpost's memory: one per list entry, and long paragraphs at the
// ends of sentences.
func Facts(text string) []string {
	var out []string
	add := func(s string) {
		if s = oneLine(s, maxFact-1); len(s) > 2 && len(out) <= maxFacts && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if len(out) > maxFacts {
			break
		}
		line = strings.TrimSpace(line)
		if line == "" || headingRE.MatchString(line) || strings.Trim(line, "-=*_ ") == "" {
			continue
		}
		line = dateRE.ReplaceAllString(bulletRE.ReplaceAllString(line, ""), "")
		line = strings.ReplaceAll(line, "**", "")
		part := ""
		for line != "" {
			next := line
			if at := sentence.FindStringIndex(line); at != nil {
				next = line[:at[1]]
			}
			line = line[len(next):]
			if part != "" && utf8.RuneCountInString(part)+utf8.RuneCountInString(next) >= maxFact {
				add(part)
				part = ""
			}
			part += next
		}
		add(part)
	}
	return out
}

func (s *scan) facts(source, project, text string) {
	if project != "" {
		project = shortKey(project)
	}
	text = clip(text, 1<<20)
	for _, t := range Facts(text) {
		if slices.ContainsFunc(s.found.Facts, func(f Fact) bool { return f.Project == project && strings.EqualFold(f.Text, t) }) {
			continue
		}
		if len(s.found.Facts) == maxFacts {
			s.found.note("Only the first %d remembered facts are read.", maxFacts)
			return
		}
		s.found.source(source)
		s.found.Facts = append(s.found.Facts, Fact{t, project})
	}
}

func (s *scan) project(p Project) {
	p.Name, p.Key = oneLine(p.Name, 80), shortKey(p.Key)
	if p.Name == "" || s.seen["p:"+p.Key] {
		return
	}
	if len(s.found.Projects) == maxProjects {
		s.found.note("Only the first %d projects are read.", maxProjects)
		return
	}
	var keep []Doc
	for _, d := range p.Docs {
		switch {
		case strings.TrimSpace(d.Text) == "":
			continue
		case len(d.Text) > maxDoc || s.docs+len(d.Text) > maxDocsTotal || len(keep) == maxDocs:
			s.found.note("Some documents of the project %s are left out: there are too many, or they are too large.", p.Name)
			continue
		}
		s.docs += len(d.Text)
		keep = append(keep, d)
	}
	p.Docs = keep
	p.Instructions = clip(strings.TrimSpace(p.Instructions), maxInstr)
	s.docs += len(p.Instructions)
	s.seen["p:"+p.Key] = true
	s.found.source(p.Source)
	s.found.Projects = append(s.found.Projects, p)
}
