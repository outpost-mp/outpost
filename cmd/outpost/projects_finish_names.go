package main

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// A model writes names of other programs from memory: a key in a file format, a header, an environment variable. A wrong
// one compiles, and its tests pass because they use the same wrong name. The change alone does not show it; how the
// repository writes such names elsewhere often does, so each name that the change brings is read beside those.

const (
	maxNewNames  = 10 // names of one change that are looked at
	maxNameLooks = 12 // names used the same way that are shown for one
)

const pullNamesSystem = `A change uses names that are nowhere else in the repository. Such names of file formats, services and other programs are often written from memory and wrong, and a test that uses the same wrong name still passes. For each new name you see the line that uses it and names that the repository uses in the same place.

Compare the new name with them: does it start with the same kind of group, is it built the same way, does what it stands for belong to that group? Think of where the format or program that it belongs to is defined, and of what it calls this. A name that this program makes up for itself cannot be wrong.

` + reviewRules + `

Answer with JSON only. In "notes" say for each new name who defines it and how the names beside it are built, in at most 200 words. Then the names that are most likely wrong: {"notes":"...","findings":[{"file":"path","line":"the line that uses it, copied exactly","problem":"why the name is likely wrong, without a guess at the right one"}]}
When none is: {"notes":"...","findings":[]}`

var (
	codeFileRe = regexp.MustCompile(`(?i)\.(go|py|js|mjs|cjs|jsx|ts|tsx|rs|java|kt|swift|c|cc|cpp|h|hpp|cs|rb|php|scala|lua|sh|ps1)$`)
	// what stands right before the name, then the name: meta["general.name"], getenv('HOME_DIR')
	newNameRe = regexp.MustCompile("([\\pL_][\\pL\\pN_]{2,})([\\[(])\\s*[\"'`]([A-Za-z][A-Za-z0-9]*(?:[._/:-][A-Za-z0-9]+)+)[\"'`]")
)

var inTestDir = regexp.MustCompile(`(?i)(^|/)(tests?|testing|e2e|specs?|fixtures)/`)

// What Outpost finds by looking at the files, prRemark.Kind. A local model talked itself out of right ones ("in memory only"),
// so they stand while the files say so. When the fixer changes nothing, a model reads its reasons.
const (
	remarkNoTest    = "test"
	remarkNoElement = "element"
	remarkLate      = "late"
)

func lookedUp(repo string, files, fresh []pullFile, ask string) []prRemark {
	list := append(lateRefusals(fresh, ask), missingElements(repo, fresh)...)
	if r, ok := missingTest(repo, files, ask); ok {
		list = append(list, r)
	}
	return list
}

// newName is a name in the change that the repository has nowhere else.
type newName struct {
	File, Name, Line string
	in               string   // what stands before it: meta[
	Like             []string // how the repository uses others in the same place
}

// newNames finds them. Test files are left out: a name that only they use does no harm.
func newNames(repo string, files []pullFile) []newName {
	var list []newName
	added := map[string][]string{} // by file: the lines the change brings
	for _, f := range files {
		if !f.read() {
			continue
		}
		for _, l := range strings.Split(f.Text, "\n") {
			if !strings.HasPrefix(l, "+") {
				continue
			}
			l = l[1:]
			added[f.Path] = append(added[f.Path], l)
			if isTestPath(f.Path) || inTestDir.MatchString(f.Path) || !codeFileRe.MatchString(f.Path) {
				continue
			}
			for _, m := range newNameRe.FindAllStringSubmatch(l, -1) {
				if !slices.ContainsFunc(list, func(n newName) bool { return n.Name == m[3] }) {
					list = append(list, newName{File: f.Path, Name: m[3], Line: strings.TrimSpace(l), in: m[1] + m[2]})
				}
			}
		}
	}
	if len(list) == 0 {
		return nil
	}
	uses := make([]*regexp.Regexp, len(list))
	for i, n := range list {
		uses[i] = regexp.MustCompile(`\b` + regexp.QuoteMeta(n.in) + `[^\])\n]{0,80}[\])]`)
	}
	known := make([]bool, len(list))
	for _, f := range promptFiles(repo) {
		if !codeFileRe.MatchString(f.Path) && !docFileRe.MatchString(f.Path) || notRead.MatchString(f.Path) {
			continue
		}
		full, err := safeJoin(repo, f.Path)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		text := string(b)
		for _, l := range added[f.Path] { // what is left was there before
			text = strings.Replace(text, l, "", 1)
		}
		for i := range list {
			if known[i] {
				continue
			}
			if strings.Contains(text, list[i].Name) {
				known[i] = true
				continue
			}
			if isTestPath(f.Path) || path.Ext(f.Path) != path.Ext(list[i].File) {
				continue
			}
			for _, u := range uses[i].FindAllString(text, 40) {
				if len(list[i].Like) < maxNameLooks && strings.ContainsAny(u, "\"'`") && !slices.Contains(list[i].Like, u) {
					list[i].Like = append(list[i].Like, u)
				}
			}
		}
	}
	var out []newName
	for i, n := range list {
		if !known[i] && len(n.Like) >= 3 && len(out) < maxNewNames { // with fewer there is nothing to compare it with
			out = append(out, n)
		}
	}
	return out
}

// namesText is newNames for a prompt.
func namesText(list []newName) string {
	var b strings.Builder
	for _, n := range list {
		fmt.Fprintf(&b, "=== %s ===\nNew name: %s\nThe line that uses it: %s\nIn the same place the repository uses:\n%s\n\n", n.File, n.Name, clip(n.Line, 300), strings.Join(n.Like, "\n"))
	}
	return b.String()
}

// Page elements a browser test looks for: [data-act="save"] and #save-button.
var (
	pageAttrRe = regexp.MustCompile("\\[[a-z][a-z-]*\\s*[*^$~|]?=\\s*\\\\?[\"']?([A-Za-z][\\w-]{3,})\\\\?[\"']?\\s*\\]")
	pageIDRe   = regexp.MustCompile("[\"'` >(]#([A-Za-z][\\w-]{3,})")
	pageUseRe  = regexp.MustCompile(`(?i)click|locator|selector|fill|querySelector|getElement|cy\.get|check\(|inner_?text`)
	hexColour  = regexp.MustCompile(`^[0-9A-Fa-f]{3,8}$`)
)

// missingElements are remarks about new browser tests that look for something no page of the repository has: such a test
// can only fail, and nothing says so where browser tests are not among the checks.
func missingElements(repo string, files []pullFile) []prRemark {
	var found []prRemark
	var names []string
	for _, f := range files {
		if !f.read() || !codeFileRe.MatchString(f.Path) || !isTestPath(f.Path) && !inTestDir.MatchString(f.Path) {
			continue
		}
		for _, l := range strings.Split(f.Text, "\n") {
			if !strings.HasPrefix(l, "+") || !pageUseRe.MatchString(l) {
				continue
			}
			for _, re := range []*regexp.Regexp{pageAttrRe, pageIDRe} {
				for _, m := range re.FindAllStringSubmatch(l, -1) {
					if hexColour.MatchString(m[1]) || slices.Contains(names, m[1]) || len(names) >= 4*maxNewNames {
						continue
					}
					names = append(names, m[1])
					found = append(found, prRemark{Kind: remarkNoElement, File: f.Path, Quote: clip(plainLine(l), 300), State: remarkOpen,
						Problem: fmt.Sprintf("The test looks for %q, and no page or program file of the repository has that name, so the test can only fail. Search for what the element is really called.", m[1])})
				}
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	pages := false
	for _, f := range promptFiles(repo) {
		if isTestPath(f.Path) || inTestDir.MatchString(f.Path) || docFileRe.MatchString(f.Path) || strings.HasPrefix(f.Path, "vendor/") {
			continue
		}
		full, err := safeJoin(repo, f.Path)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		for i, n := range names {
			if n != "" && strings.Contains(string(b), n) {
				names[i], pages = "", true
			}
		}
	}
	if !pages {
		return nil // none is here at all: the test is for pages from somewhere else
	}
	var out []prRemark
	for i, r := range found {
		if names[i] != "" {
			out = append(out, r)
		}
	}
	return out[:min(len(out), 3)]
}

var (
	mustStay    = regexp.MustCompile(`(?i)\b(stays?|remains?|left|leaves?|keeps?|kept)\b[^.\n]{0,40}\b(as (it|they) (is|was|are|were)|unchanged|untouched|alone|the same)\b|\bnothing\b[^.\n]{0,20}\b(changed|saved|written)\b`)
	refusalRe   = regexp.MustCompile(`^\s*(return\b.*(\berr\b|\bErr|errors\.|Errorf)|raise\b|throw\b)`)
	setsFieldRe = regexp.MustCompile(`^\s+((?:\w+\.)+\w+)\s*=[^=]`)
	madeHereRe  = regexp.MustCompile(`^\s*(?:(?:var|let|const)\s+)?(\w+)(?:\s*,\s*\w+)*\s*:?=[^=]`)
)

// lateRefusals are remarks about a new error return below lines of the same function that have set something already, for a
// request that says that something stays as it was. Local models did not see it, also when they were asked for just that:
// they took "not saved" for "not changed".
func lateRefusals(files []pullFile, ask string) []prRemark {
	if !mustStay.MatchString(ask) {
		return nil
	}
	var out []prRemark
	for _, f := range files {
		if !f.read() || !codeFileRe.MatchString(f.Path) || isTestPath(f.Path) || inTestDir.MatchString(f.Path) {
			continue
		}
		lines := strings.Split(f.Text, "\n")
		for i, l := range lines {
			if !strings.HasPrefix(l, "+") || !refusalRe.MatchString(l[1:]) {
				continue
			}
			var set []string
			made := map[string]bool{}
			for j := i - 1; j >= 0; j-- {
				if lines[j] == "" || lines[j][0] == '-' {
					continue
				}
				if lines[j][0] == '@' {
					break
				}
				code := lines[j][1:]
				if code != "" && !strings.ContainsAny(code[:1], " \t})#/") { // the function's first line
					break
				}
				if m := setsFieldRe.FindStringSubmatch(code); m != nil && !slices.Contains(set, m[1]) {
					set = append(set, m[1])
				} else if m := madeHereRe.FindStringSubmatch(code); m != nil {
					made[m[1]] = true
				}
			}
			set = slices.DeleteFunc(set, func(s string) bool { base, _, _ := strings.Cut(s, "."); return made[base] })
			if len(set) == 0 {
				continue
			}
			slices.Reverse(set)
			out = append(out, prRemark{Kind: remarkLate, File: f.Path, Quote: clip(plainLine(l), 300), State: remarkOpen,
				Problem: "This refusal comes after the same function may have set " + fewOf(set) + ". Those stay changed in memory when it refuses, also when nothing is saved, and the request says that it must stay as it was. The check belongs before anything is set."})
			break // one for a file: moving the check settles them together
		}
	}
	return out
}
