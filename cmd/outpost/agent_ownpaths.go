package main

import (
	"regexp"
	"strings"
)

// A full path to a job's folder: <anything>/work/ws_<id>, or the same with a drive letter and backslashes on Windows.
// The spaced forms are for a path that a quote opens ("Application Support"). A space there cannot be followed by
// another path or an option, so that a command line in quotes is not taken for one path.
var (
	ownPathRe       = regexp.MustCompile("^(?:[A-Za-z]:)?/(?:[^\\s\"'\\\\$`;&|<>()*?\\[\\]{}:,]*/)?work/ws_([0-9A-Za-z_-]+)")
	ownPathSpacedRe = regexp.MustCompile("^(?:[A-Za-z]:)?/(?:(?:[^ \n\"'\\\\$`;&|<>*?\\[\\]{}:,]| [^-/ \n\"'\\\\$`;&|<>*?\\[\\]{}:,])*/)?work/ws_([0-9A-Za-z_-]+)")
	ownPathWinRe    = regexp.MustCompile("^[A-Za-z]:\\\\(?:[^\\s\"'$%`;&|<>()*?\\[\\]{}]*\\\\)?work\\\\ws_([0-9A-Za-z_-]+)")
)

// folderChangeRe is a change of folder that is over before what follows it, or an option that makes a program work in
// another one (make -C sub).
var folderChangeRe = regexp.MustCompile(`(?i:\b(cd|chdir|pushd|push-location|set-location|sl)\b[^;&|\n]*[;&|\n])|\s(-C|--prefix|--dir|--directory|--cwd)[ =]`)

// hiddenRoot stands for the project folder in what showsHidden reads: a path after it is not from where a cd led.
const hiddenRoot = "\x01"

// notPlain is what makes a command's quoting more than '…', "…" and "\": $'…', $(…), backticks, comments,
// here-documents and joined lines. rewriteOwnPaths does not follow those, so it cannot tell where a variable would
// be expanded, or whether putting one in would turn a text into a command.
var notPlain = []string{"$", "`", "#", "<<", "\\\n"}

// rewriteOwnPaths finds full paths to the task's own work folder anywhere in a command.
//
// rel has them made relative (folder/tail becomes ./tail, the folder alone "."): all checks and logs use it. sh
// differs from it only in how the folder is spelled, as $OUTPOST_WS, the folder the command really runs in: a POSIX
// node runs that, so the path holds after a cd or with make -C. sh is "" for a command that is not plain, and then,
// as on Windows, rel is run. hid is rel for showsHidden, with hiddenRoot in front of each path. late says that a path stands after a change of folder, where rel would mean another
// file. n is the number of paths rewritten.
//
// A path that could lead out of the folder stays as it is, and outsideWorkspace refuses it.
func rewriteOwnPaths(command string, own func(jobID string) bool) (rel, sh, hid string, n int, late bool) {
	var relB, shB, hidB strings.Builder
	lastRel, lastSh := 0, 0
	quote, opened := byte(0), 0 // the quote we are inside (0 for none) and where it began
	nested := false             // a path inside a quoted command line, where a variable would be split at spaces
	for i := 0; i < len(command); i++ {
		c := command[i]
		if i == 0 || strings.IndexByte(" \t\r\n\"'=<>|;&(", command[i-1]) >= 0 {
			re, win := ownPathRe, false
			if ownPathWinRe.MatchString(command[i:]) {
				re, win = ownPathWinRe, true
			} else if quote != 0 && i > 0 && command[i-1] == quote {
				re = ownPathSpacedRe
			}
			if m := re.FindStringSubmatch(command[i:]); m != nil && !strings.Contains(m[0], "..") && own(m[1]) {
				end := i + len(m[0])
				if staysInside(command[end:], quote, win) {
					repl, tail := ".", end
					for tail < len(command) && (command[tail] == '/' || win && command[tail] == '\\') {
						tail++
					}
					// "./tail", not "tail": that could be read as an option, the home folder, a built-in command
					// ("test") or a program from the PATH, and a quote may follow the slash (folder/"sub").
					if tail > end {
						repl = "./"
						if win {
							repl = `.\`
						}
					}
					relB.WriteString(command[lastRel:i] + repl)
					hidB.WriteString(command[lastRel:i] + hiddenRoot + repl)
					nested = nested || quote != 0 && opened != i-1
					shB.WriteString(command[lastSh:i])
					lastRel, lastSh = tail, end // sh keeps the slashes after the folder
					switch {
					case win:
						shB.WriteString(repl)
						lastSh = tail
					case quote == '"':
						shB.WriteString("${OUTPOST_WS}")
					case quote == '\'':
						shB.WriteString(`'"$OUTPOST_WS"'`)
					default:
						shB.WriteString(`"$OUTPOST_WS"`)
					}
					n++
					late = late || folderChangeRe.MatchString(command[:i])
					i = end - 1
					continue
				}
			}
		}
		switch {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote, opened = c, i
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|(", command[i-1]) >= 0): // a comment, quotes and all
			for i+1 < len(command) && command[i+1] != '\n' {
				i++
			}
		}
	}
	relB.WriteString(command[lastRel:])
	hidB.WriteString(command[lastRel:])
	shB.WriteString(command[lastSh:])
	for _, x := range notPlain {
		if strings.Contains(command, x) {
			return relB.String(), "", hidB.String(), n, late
		}
	}
	if nested {
		return relB.String(), "", hidB.String(), n, late
	}
	return relB.String(), shB.String(), hidB.String(), n, late
}

// inRunningCopy is what a POSIX node is given for sh: the folder is taken before the command can leave it, and the
// shell stops a command that would give the variable another value.
func inRunningCopy(sh string) string {
	return "OUTPOST_WS=\"$PWD\" && readonly OUTPOST_WS && { " + sh + "\n}"
}

// staysInside reports whether what follows the folder's name, up to the end of the shell word, stays in the folder:
// the name ends there or a "/" follows, and nothing in the rest is "..", or could turn into it in the shell.
func staysInside(rest string, quote byte, win bool) bool {
	const ends = " \t\r\n;&|<>()"
	if rest != "" && !strings.ContainsRune(ends+`/"'`, rune(rest[0])) && !(win && rest[0] == '\\') {
		return false
	}
	var word strings.Builder // the rest of the word without any quotes, also those of a command line in quotes
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if quote == 0 && strings.IndexByte(ends, c) >= 0 {
			break
		}
		switch {
		case c == quote:
			quote = 0
		case c == '\'' || c == '"':
			if quote == 0 {
				quote = c
			}
		case c == '$' || c == '`' || c == '\\' && !win:
			return false
		default:
			word.WriteByte(c)
		}
	}
	w := word.String()
	// Only a "/" or the end of a word may follow: folder"." is the folder's parent once it is written ".".
	if w != "" && !strings.ContainsRune(ends+"/", rune(w[0])) && !(win && w[0] == '\\') {
		return false
	}
	if strings.Contains(w, ":/") || strings.Contains(w, ",/") { // a list, with a path that no check would see
		return false
	}
	if win { // sh, should it get a Windows path, takes the "\" out: .\./ becomes ../
		w += " " + strings.ReplaceAll(`.\`+strings.TrimLeft(w, `/\`), `\`, "")
	}
	for _, part := range strings.FieldsFunc(w, func(r rune) bool { return strings.ContainsRune("/\\=:"+ends, r) }) {
		if part == ".." || strings.HasPrefix(part, ".") && strings.ContainsAny(part, "*?[") ||
			strings.ContainsAny(part, "{}") && strings.ContainsAny(part, ".,") {
			return false
		}
	}
	return true
}
