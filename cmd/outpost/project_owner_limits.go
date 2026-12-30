package main

// What the owner said to leave alone, read from their messages: "Don't change the README", "leave config.json as it is",
// "don't delete old_notes.txt yet". A plan that does it anyway goes back to the planner once and then waits for the
// owner (project_owner_words.go). English only, and only for things that are named as files: "don't change the function
// names in stats.py" says nothing about the file. Reading too much into a sentence costs a click, never a change.

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

type limitKind int

const (
	limitCreate limitKind = iota + 1 // no such file is wanted
	limitDelete                      // it must not go or move; its text may change
	limitChange                      // hands off
)

// ownerLimit is one sentence of the owner's that says so.
type ownerLimit struct {
	said  string
	typed bool // by the person at the web UI, not sent by a program with their token
	kind  limitKind
	names []string // lower case, as written
}

const (
	limitChangeVerbs = `mak(?:e|ing) (?:any )?(?:changes?|edits?) (?:to|in)|writ(?:e|ing) to|chang(?:e|ing|ed)|touch(?:ing|ed)?|edit(?:ing|ed)?|modify(?:ing)?|modified|updat(?:e|ing|ed)|alter(?:ing|ed)?|rewrit(?:e|ing|ten)|fix(?:ing|ed)?|correct(?:ing|ed)?|overwrit(?:e|ing|ten)|replac(?:e|ing|ed)|mess(?:ing)? with|reformat(?:ting|ted)?`
	limitDeleteVerbs = `delet(?:e|ing|ed)|remov(?:e|ing|ed)|eras(?:e|ing|ed)|renam(?:e|ing|ed)|mov(?:e|ing|ed)|get(?:ting)? rid of|throw(?:ing)? (?:away|out)`
	limitCreateVerbs = `creat(?:e|ing)|add(?:ing)?|writ(?:e|ing)|mak(?:e|ing)|includ(?:e|ing)`
	limitAsItIs      = `alone|(?:exactly |just )?(?:as|like|the way) (?:it|they|that) (?:is|are)|as[ -]is|unchanged|untouched|unmodified|intact|the same`
)

var (
	limitNotRe = regexp.MustCompile(`(?i)\b(?:do not|don['’]?t|never|must not|mustn['’]?t|should not|shouldn['’]?t|may not|not to|cannot|can['’]?t|without|avoid|refrain from)\s+(?:(?:ever|please|you|also|even|yet|just yet)\s+)*(` +
		limitChangeVerbs + `|` + limitDeleteVerbs + `|` + limitCreateVerbs + `)\b`)
	limitNoneRe = regexp.MustCompile(`(?i)\b(?:no (?:changes?|edits?|updates?) (?:to|in)|hands off)\s+`)
	limitKeepRe = regexp.MustCompile(`(?i)\b(?:leav(?:e|ing)|keep(?:ing)?)\s+(.{1,120}?)[ ,]+(?:` + limitAsItIs + `)(?:[^\w]|$)`)
	limitStayRe = regexp.MustCompile("(?i)([\\w./-]+)[`'\"*]*(?: files?| folders?)? (?:(?:(?:must|should|has to|have to|needs? to|is to|are to|shall|can) )?(?:stays?|remains?|be left) (?:" + limitAsItIs +
		`)|(?:(?:must|should|may|shall)(?: not|n['’]?t)(?: be)?|cannot be|(?:is|are) not to be) (?:` + limitChangeVerbs + `|` + limitDeleteVerbs + `)|(?:is|are) off[ -]limits)(?:[^\w]|$)`)

	limitTokenRe   = regexp.MustCompile(`[\w./\\-]+(?:['’]s\b)?|[,;:()–—!?]`)
	limitFillerRe  = regexp.MustCompile(`(?i)^(?:the|a|an|any|my|our|your|this|that|these|those|existing|current|new|main|other|file|files|folder|folders|directory|directories|document|documents|whole|entire|either|both|all|of|and|or|nor|suite|anything|,)$`)
	limitAfterRe   = regexp.MustCompile(`(?i)^(?:yet|until|till|unless|without|before|after|while|when|for|in|on|at|as|so|because|since|but|if|even|either|too|also|itself|please|again|now|today|here|this|anymore|any|under|except|though|although|just|only|with|by|not|then|or|and|nor|is|it|they|you|i|we|to)$`)
	limitFolderRe  = regexp.MustCompile(`(?i)^(?:folders?|director(?:y|ies))$`)
	limitChangeRe  = regexp.MustCompile(`(?i)^(?:` + limitChangeVerbs + `)$`)
	limitDeleteRe  = regexp.MustCompile(`(?i)^(?:` + limitDeleteVerbs + `)$`)
	limitCreateRe  = regexp.MustCompile(`(?i)^(?:` + limitCreateVerbs + `)$`)
	limitNotWordRe = regexp.MustCompile(`(?i)\b(?:not|never|no|without|\w+n['’]t|dont|avoid)\b`)

	// liftChangeRe and liftDeleteRe are orders, not reports of what happened: "update the README now".
	liftChangeRe = regexp.MustCompile(`(?i)\b(?:change|edit|modify|update|alter|rewrite|fix|correct|overwrite|replace|add|write|create|extend|finish|improve)\b`)
	liftDeleteRe = regexp.MustCompile(`(?i)\b(?:delete|remove|erase|rename|move|get rid of|throw (?:away|out)|drop)\b`)
	liftAskRe    = regexp.MustCompile(`(?i)^(?:ok(?:ay)?,? |and |now |then )*(?:can|could|would|will|please)\b`)
)

// docStems are names that people write without their ending.
var docStems = routeWordSet("readme license licen" + "ce changelog contributing makefile dockerfile")

// dirWords are folders that people name without saying "folder".
var dirWords = routeWordSet("docs tests test examples scripts")

// ownerLimits finds the limits in a message of the owner's. Quoted lines and code say nothing.
func ownerLimits(text string, typed bool) (out []ownerLimit) {
	for _, s := range saidSentences(clip(text, limitTextMax)) {
		add := func(kind limitKind, names []string) {
			if len(names) > 0 {
				out = append(out, ownerLimit{said: s, typed: typed, kind: kind, names: names})
			}
		}
		for _, m := range limitNotRe.FindAllStringSubmatchIndex(s, limitMaxHits) {
			kind, rest := limitChange, s[m[1]:]
			switch verb := s[m[2]:m[3]]; {
			case limitDeleteRe.MatchString(verb):
				kind = limitDelete
			case limitCreateRe.MatchString(verb):
				kind = limitCreate
			}
			names, more := limitNames(rest)
			add(max(kind, more), names)
		}
		for _, m := range limitNoneRe.FindAllStringIndex(s, limitMaxHits) {
			names, _ := limitNames(s[m[1]:])
			add(limitChange, names)
		}
		for _, m := range limitKeepRe.FindAllStringSubmatch(s, limitMaxHits) {
			names, _ := limitNames(m[1])
			add(limitChange, names)
		}
		for _, m := range limitStayRe.FindAllStringSubmatch(s, limitMaxHits) {
			names, _ := limitNames(m[1])
			add(limitChange, names)
		}
	}
	return out
}

// limitNames reads the files at the start of what follows "don't change". It ends where the sentence turns to something
// else, and drops a name that only describes the next word ("the README title"). more is the strongest verb met on the
// way ("don't delete or change x").
func limitNames(s string) (names []string, more limitKind) {
	toks := limitTokenRe.FindAllString(strings.ToValidUTF8(s[:min(len(s), limitTailMax)], ""), -1)
	last := "" // the token before
	for i, tok := range toks {
		low := strings.ToLower(strings.Trim(tok, "."))
		named := len(names) > 0 && last == names[len(names)-1]
		switch {
		case low == "":
			continue
		case strings.HasSuffix(low, "'s") || strings.HasSuffix(low, "’s"):
			return names, more // part of the file
		case i > 0 && limitVerb(low) > 0 && !named:
			if len(names) > 0 && last != "or" && last != "nor" {
				return names, more // "and fix stats.py"
			}
			more = max(more, limitVerb(low))
		case limitFillerRe.MatchString(low) || (low == "in" || low == "inside") && len(names) == 0:
			if limitFolderRe.MatchString(low) && named {
				names[len(names)-1] = strings.TrimSuffix(names[len(names)-1], "/") + "/"
			}
		case strings.ContainsAny(low, "/\\") || docStems[low] || dirWords[low] || strings.Contains(strings.Trim(low, "."), "."):
			names = append(names, strings.TrimPrefix(strings.ReplaceAll(low, `\`, "/"), "./"))
			last = names[len(names)-1]
			continue
		case i+1 < len(toks) && limitFolderRe.MatchString(toks[i+1]):
			names = append(names, low)
			last = low
			continue
		default:
			if named && !limitAfterRe.MatchString(low) && !strings.Contains(",;:()–—!?", low) {
				names = names[:len(names)-1] // "the README title"
			}
			return names, more
		}
		last = low
	}
	return names, more
}

func limitVerb(w string) limitKind {
	switch {
	case limitChangeRe.MatchString(w):
		return limitChange
	case limitDeleteRe.MatchString(w):
		return limitDelete
	case limitCreateRe.MatchString(w):
		return limitCreate
	}
	return 0
}

// fileOp is something a plan does, or did, to a file.
type fileOp struct {
	file string
	kind limitKind // limitCreate: a new file; limitChange: one that exists is written; limitDelete: it goes or moves
}

// covers reports whether the limit is about what op does.
func (l ownerLimit) covers(op fileOp) bool {
	if l.kind != limitChange && l.kind != op.kind || l.kind == limitChange && op.kind == limitCreate {
		return false
	}
	return slices.ContainsFunc(l.names, func(n string) bool { return meansFile(n, op.file) })
}

// meansFile reports whether a name as a person writes it means the file: its path or the end of it, its name, a folder
// it is in, "README" for README.md, "tests" for a test file.
func meansFile(name, file string) bool {
	file = strings.ToLower(shortRel(file))
	base := path.Base(file)
	switch dir := strings.TrimSuffix(name, "/"); {
	case name == file || strings.HasSuffix(file, "/"+name):
		return true
	case strings.HasSuffix(name, "/") || dirWords[name]:
		if strings.HasPrefix(file, dir+"/") || strings.Contains(file, "/"+dir+"/") {
			return true
		}
		return (name == "tests" || name == "test") && isTestFilePath(file)
	}
	return docStems[name] && strings.TrimSuffix(base, path.Ext(base)) == name
}

// mentions reports whether a sentence names the file in any way, also "the old notes" for old_notes.txt.
func mentions(sentence, file string) bool {
	for _, tok := range limitTokenRe.FindAllString(strings.ToLower(sentence), -1) {
		tok = strings.TrimSuffix(strings.TrimSuffix(strings.Trim(tok, "."), "'s"), "’s")
		if tok != "" && (meansFile(tok, file) || meansFile(strings.TrimSuffix(tok, "/")+"/", file)) {
			return true
		}
	}
	words := func(s string) string {
		return " " + strings.Join(wordRe.FindAllString(strings.ReplaceAll(s, "_", " "), -1), " ") + " "
	}
	base := strings.ToLower(path.Base(shortRel(file)))
	stem := words(strings.TrimSuffix(base, path.Ext(base)))
	return len(stem) > 5 && strings.Contains(words(strings.ToLower(sentence)), stem)
}

// ordersOp reports whether the owner orders in this message what op does: the file must be what the verb is about, as
// "fix stats.py as the README says" orders nothing for the README.
func ordersOp(text string, op fileOp) bool {
	verb := liftChangeRe
	if op.kind == limitDelete {
		verb = liftDeleteRe
	}
	return slices.ContainsFunc(saidSentences(clip(text, limitTextMax)), func(s string) bool {
		if !orders(s) || liftKeepRe.MatchString(s) {
			return false
		}
		for _, m := range verb.FindAllStringIndex(s, limitMaxHits) {
			names, _ := limitNames(s[m[1]:])
			if in := liftIntoRe.FindStringIndex(s[m[0]:]); in != nil {
				more, _ := limitNames(s[m[0]+in[1]:])
				names = append(names, more...)
			}
			if slices.ContainsFunc(names, func(n string) bool { return meansFile(n, op.file) }) {
				return true
			}
		}
		return false
	})
}

// asksToDelete is wider, as a plan that deletes waits in any case: "delete the old notes" names old_notes.txt.
func asksToDelete(text, file string) bool {
	return slices.ContainsFunc(saidSentences(clip(text, limitTextMax)), func(s string) bool {
		return orders(s) && liftDeleteRe.MatchString(s) && mentions(s, file)
	})
}

func orders(s string) bool {
	return !limitNotWordRe.MatchString(s) && (!strings.HasSuffix(strings.TrimSpace(s), "?") || liftAskRe.MatchString(s))
}

const (
	limitTextMax = 8000 // characters of a message that are read for limits and orders
	limitTailMax = 300  // bytes after a verb
	limitMaxHits = 20   // verbs in a sentence
)

var (
	liftKeepRe = regexp.MustCompile(`(?i)\b(?:keep|leave|stays?|restore|revert)\b`)
	// liftIntoRe: "add an example to the README"
	liftIntoRe = regexp.MustCompile(`(?i)^(?:add|write|put|insert|include)\b[^,;:]{0,80}? (?:to|into|in) `)
)
