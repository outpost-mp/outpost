package main

// The files that go from the project chat into a thread: what was attached to the message the thread is started (or
// sent a follow-up) on, and earlier files that the brief names. They are copied next to the thread, so from there on
// they are its own: the same limits, paid models get them by the same rules and nodes only see them in the request.

import (
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// threadFiles is what to copy: documents and pictures of the parent chat.
type threadFiles struct {
	docs   []DocInfo
	images []string
}

func (f threadFiles) any() bool { return len(f.docs)+len(f.images) > 0 }

// pictureWordRe finds a brief that points at an earlier picture ("the screenshot", not "a docker image"). Pictures
// keep no file name to be called by.
var pictureWordRe = regexp.MustCompile(`(?i)\b(the|that|this|these|those|my|attached|earlier|above)\s+(screen ?shots?|pictures?|photos?|images?)\b`)

// pictureReach is how many of the owner's messages back such a brief looks: an old picture is rarely the one meant.
const pictureReach = 4

// filesForThread picks what goes with brief from the messages of the project chat, newest rules first: everything on
// the owner's last message, then earlier documents the brief names, and the newest earlier pictures when it speaks of
// one and the message has none.
func filesForThread(msgs []ChatMsg, brief string) threadFiles {
	var f threadFiles
	last := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" && len(msgs[i].Tasks)+len(msgs[i].Threads) == 0 {
			last = i
			break
		}
	}
	if last < 0 {
		return f
	}
	seen := map[string]bool{}
	own := ownExchange(msgs)             // none when it is a report Outpost wrote
	for j := len(own) - 1; j >= 0; j-- { // newest first: it wins a name, and a place within the limits of one message
		m := msgs[own[j]]
		for k := len(m.Docs) - 1; k >= 0; k-- {
			if !seen[strings.ToLower(m.Docs[k].Name)] && len(f.docs) < maxChatDocs {
				f.docs = append(f.docs, m.Docs[k])
			}
		}
		for _, d := range m.Docs { // only now: two files of one name on one message are two files
			seen[strings.ToLower(d.Name)] = true
		}
		for k := len(m.Images) - 1; k >= 0; k-- {
			if len(f.images) < maxTaskImages {
				f.images = append(f.images, m.Images[k])
			}
		}
	}
	slices.Reverse(f.docs) // back to the order they were attached in
	slices.Reverse(f.images)
	lower := strings.ToLower(brief)
	wantPictures := len(f.images) == 0 && pictureWordRe.MatchString(brief)
	for i, back := last, 0; i >= 0; i-- {
		m := msgs[i]
		if m.Role != "user" {
			continue
		}
		back++
		for _, d := range m.Docs {
			name := strings.ToLower(d.Name)
			if !seen[name] && len(f.docs) < maxChatDocs && namesFile(lower, name) {
				f.docs = append(f.docs, d)
				seen[name] = true
			}
		}
		if wantPictures && back <= pictureReach && len(m.Images) > 0 {
			f.images, wantPictures = slices.Clone(m.Images), false
		}
	}
	return f
}

// namesFile reports whether text has name as a whole word ("a.csv" is not named by "data.csv").
func namesFile(text, name string) bool {
	if name == "" {
		return false
	}
	re, err := regexp.Compile(`(^|[^\p{L}\p{N}_.-])` + regexp.QuoteMeta(name) + `($|[^\p{L}\p{N}_-])`)
	return err == nil && re.MatchString(text)
}

// takeFiles copies f from the chat src next to ch, for the message msgID. failed names what could not be copied.
func (ch *Chat) takeFiles(src *Chat, msgID string, f threadFiles) (docs []DocInfo, images []string, failed []string) {
	copyTo := func(from, to string) bool {
		b, err := os.ReadFile(from)
		if err == nil {
			err = writeFileAtomic(to, b, 0o600)
		}
		if err != nil {
			log.Printf("chat %s: could not copy an attached file: %v", ch.ID, explainErr(err))
		}
		return err == nil
	}
	safe := func(n string) bool { return n != "" && !strings.ContainsAny(n, `/\`) }
	if len(f.docs) > 0 {
		os.MkdirAll(ch.docsDir(), 0o700)
	}
	for i, d := range f.docs {
		n := msgID + "-" + strconv.Itoa(i+1)
		if !safe(d.File) || !copyTo(filepath.Join(src.docsDir(), d.File), filepath.Join(ch.docsDir(), n+".txt")) {
			failed = append(failed, d.Name)
			continue
		}
		orig := d.Orig
		d.File, d.Orig = n+".txt", ""
		if safe(orig) && copyTo(filepath.Join(src.docsDir(), orig), filepath.Join(ch.docsDir(), n+".orig")) {
			d.Orig = n + ".orig"
		}
		docs = append(docs, d)
	}
	if len(f.images) > 0 {
		os.MkdirAll(ch.imagesDir(), 0o700)
	}
	for _, name := range f.images {
		n := newID("img") + filepath.Ext(name)
		if !safe(name) || !copyTo(filepath.Join(src.imagesDir(), name), filepath.Join(ch.imagesDir(), n)) {
			failed = append(failed, "a picture")
			continue
		}
		images = append(images, n)
	}
	return docs, images, failed
}

// paidProvider names the paid service that the model choice node sends this person's messages to, "" for the nodes.
func (c *Controller) paidProvider(p *Project, node, uid string) string {
	if isCloudNode(node) {
		return parseCloudPick(node).planner
	}
	if node != chatPlanner || p == nil {
		return ""
	}
	if _, cloud := c.resolveProjectPlanner(p, uid); !cloud {
		return ""
	}
	planner, _, _, _, _ := c.projectPlanner(p, uid)
	if strings.HasPrefix(planner, "node:") {
		return "" // the planner's node cannot be used now, which is no reason to call it paid
	}
	return firstNonEmpty(planner, "paid")
}

// filesAllowed reports whether files of a message that provider from answered may go to a thread on provider to.
// Files must not reach a paid service only because the thread uses it.
func filesAllowed(from, to string) bool { return to == "" || to == from }

// dropMsgFiles removes the copies made for a message that is not delivered.
func (ch *Chat) dropMsgFiles(msg ChatMsg) {
	for _, d := range msg.Docs {
		os.Remove(filepath.Join(ch.docsDir(), d.File))
		if d.Orig != "" {
			os.Remove(filepath.Join(ch.docsDir(), d.Orig))
		}
	}
	for _, name := range msg.Images {
		os.Remove(filepath.Join(ch.imagesDir(), name))
	}
}
