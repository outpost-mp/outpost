package main

// Guards against mistakes that were made more than once (docs/roadmap/repeated-mistakes.md). Each test reads the
// source, as TestLockOrder and TestNoWaitingUnderLock do, and fails when a new place has the shape of an old fault.
// A place that was looked at and is right goes in the test's list with the reason. A pass is not proof: the tests
// know the faults by what they look like.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// guardDirs are the folders with code that ends up in the binary, seen from this package's folder.
var guardDirs = []string{".", "../../transfer", "../../internal/gate", "../../internal/gguf", "../../internal/llm", "../../internal/mcppkg",
	"../../internal/mcprun", "../../internal/netguard", "../../internal/platform", "../../internal/sandbox", "../../internal/store", "../../internal/toolscript"}

type guardFile struct {
	name string // "node.go", or "internal/sandbox/linux.go" outside this package
	ast  *ast.File
	src  []byte
}

// guardSource parses every file that is not a test.
func guardSource(t *testing.T) (*token.FileSet, []guardFile) {
	t.Helper()
	fset := token.NewFileSet()
	var out []guardFile
	for _, d := range guardDirs {
		files, _ := filepath.Glob(filepath.Join(d, "*.go"))
		sort.Strings(files)
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := parser.ParseFile(fset, f, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.ToSlash(f)
			name = strings.TrimPrefix(name, "../../")
			out = append(out, guardFile{name: name, ast: parsed, src: src})
		}
	}
	if len(out) < 300 {
		t.Fatalf("only %d source files found: is this test still reading the right folders?", len(out))
	}
	return fset, out
}

// calleeName is "pkg.Func" for a call of a package function or a method on a plain name, else "".
func calleeName(call *ast.CallExpr) string {
	if s, ok := call.Fun.(*ast.SelectorExpr); ok {
		if x, ok := s.X.(*ast.Ident); ok {
			return x.Name + "." + s.Sel.Name
		}
	}
	return ""
}

// ---- programs that Outpost starts ----
//
// The fault (git in PR 913, apt-get and an AppImage here): a program is started with a time limit and its output is
// collected. At the limit the program is ended, but the wait for the output goes on for as long as anything it
// started keeps the output open: for good, with a helper that is stuck. cmd.WaitDelay ends that wait. And a program
// started with no time limit at all is waited for as long as it likes.
//
// Every function that starts a program must set a time limit (exec.CommandContext) and cmd.WaitDelay, or be listed.

// programStartsDecided: "file:function" -> why this start needs no time limit, or no wait limit.
var programStartsDecided = map[string]string{
	// Servers and helpers that Outpost supervises: started, watched, and stopped by the code that owns them.
	"sealed_box.go:runSealedBox":                   "the app itself, as long as its unit runs: its one Wait is here, and it is stopped with the unit or when the controller stays away",
	"node_llama.go:start":                          "llama-server: supervised by llamaMgr (watch, stop)",
	"node_embed.go:ensureOnce":                     "the embedding server: supervised by embedMgr, stopped when idle",
	"node_rpc.go:launchOnce":                       "rpc-server: supervised by rpcMgr",
	"node_gpucheck.go:run":                         "llama-bench: a child with a timer of its own, ended when its load is replaced and by stopServers",
	"node_sd.go:newSDCmd":                          "the picture server: supervised by sdMgr",
	"node_vllm.go:runOnce":                         "vLLM: supervised by vllmMgr",
	"node_mcp.go:mcpRuntime":                       "a connector program: supervised by internal/mcprun, stopped when idle",
	"node_awake_darwin.go:keepAwake":               "caffeinate runs for as long as the node does; ps answers at once",
	"controller_localnode.go:runLocalNodeOnce":     "the built-in node: runs for as long as the controller does",
	"browse_driver.go:runBrowseDriver":             "the app under test and the browser: output goes to a file or a pipe the driver owns, and both are ended with their group when the driver returns; the node's time limit ends the driver",
	"internal/toolscript/child.go:RunChild":        "the script child: ended by its own timer (childSlack) and by the controller",
	"internal/sandbox/sealed_linux.go:startSealed": "the sandbox's own second stage: it is the command, ended with it",
	"internal/sandbox/watch_linux.go:runWatcher":   "the sandbox watcher: it is the command, ended with it",
	// The same program started again: launcher, service, tray.
	"relaunch_windows.go:runChildLoop":          "the launcher runs its child for as long as the node runs",
	"relaunch_windows.go:relaunch":              "starts the next version and does not wait for it",
	"service_windows.go:loop":                   "the service runs its child for as long as the node runs",
	"typed_command_windows.go:passOn":           "a command a person typed, run by the newer program: it takes as long as that command does",
	"tray_newest_windows.go:traySwitchToNewest": "starts the newest tray and does not wait for it",
	"install_windows.go:startTrayDetached":      "starts the tray and does not wait for it",
	"tray_launch_linux.go:launchTrayNow":        "starts the tray and does not wait for it",
	"tray_linux.go:startNodeProcess":            "a click in the tray: pkexec waits for the person's password",
	"tray_windows.go:startNodeProcess":          "a click in the tray: starts the node and does not wait for it",
	"tray_darwin.go:startNodeProcess":           "a click in the tray: launchctl and the password dialog",
	"tray_linux.go:openURL":                     "opens the browser and does not wait for it",
	"tray_windows.go:openURL":                   "opens the browser and does not wait for it",
	"tray_darwin.go:openURL":                    "opens the browser and does not wait for it",
	"tray_ui_darwin.go:trayRunUI":               "the menu bar helper runs for as long as the tray does",
	"cli_launch.go:cliLaunch":                   "outpost launch: the person's own tool, in their terminal, for as long as they use it",
	// Commands a person runs in a terminal and watches (install, uninstall, share, restore, a password prompt).
	"admin.go:readPassword":                  "stty around a password prompt in a terminal",
	"share_mount.go:readSecret":              "stty around a password prompt in a terminal",
	"backup.go:startAfterRestore":            "outpost restore, run by a person: systemctl",
	"backup.go:stopControllerService":        "outpost restore, run by a person: systemctl",
	"backup.go:controllerServiceRuns":        "outpost install, restore and reset-password, run by a person: systemctl",
	"install.go:runUninstall":                "outpost uninstall, run by a person: systemctl",
	"install.go:writeUnitText":               "outpost install, run by a person: systemctl",
	"install.go:runResetPassword":            "outpost reset-password, run by a person: systemctl",
	"install.go:restartControllerService":    "outpost reset-password, run by a person: systemctl",
	"install.go:openPeerPort":                "outpost install, run by a person: ufw and firewall-cmd",
	"install_launchd.go:installNodeDarwin":   "outpost install on a Mac, run by a person: launchctl",
	"install_launchd.go:uninstallNodeDarwin": "outpost uninstall on a Mac, run by a person: launchctl",
	"share_mount.go:ensureMountHelper":       "outpost share mount, run by a person with sudo: the package manager",
	"share_mount.go:isMounted":               "outpost share, run by a person: mount only lists (and only where /proc/self/mounts is missing)",
	"share_mount.go:shareMount":              "outpost share mount, run by a person with sudo: a server that does not answer shows as a command that waits, and Ctrl+C ends it",
	"share_mount.go:shareMountDarwin":        "outpost share mount on a Mac, run by a person with sudo",
	"share_mount.go:shareUnmount":            "outpost share unmount, run by a person with sudo",
	// Left as found on 2026-12-24, with what limits them today. Each is a candidate for toolCmd.
	"install_migrate.go:migrateControllerUnit":    "runs once at a controller start under systemd; systemctl and systemd-run give up by themselves when systemd does not answer",
	"install_migrate.go:runUnitCheck":             "the unit check, started by systemd-run outside the service; systemctl gives up by itself",
	"firewall_windows.go:migratePeerFirewallRule": "runs once at a node start on Windows (PowerShell); no time limit yet, not changed without a Windows machine to try it on",
	"firewall_windows.go:hiddenCmd":               "only builds the command for the caller above and for the installer",
	"service_windows.go:addDefenderExclusion":     "outpost install on Windows, run by a person (PowerShell)",
	"internal/platform/acl_windows.go:ICACLS":     "icacls on one file or folder, at install and at a launcher swap; no time limit yet, not changed without a Windows machine to try it on",
}

func TestEveryProgramStartHasAWaitLimit(t *testing.T) {
	_, files := guardSource(t)
	seen, used := 0, map[string]bool{}
	for _, f := range files {
		// Functions, and functions kept in package variables (var runProbe = func...), by name.
		bodies := map[string]*ast.BlockStmt{}
		for _, d := range f.ast.Decls {
			switch v := d.(type) {
			case *ast.FuncDecl:
				if v.Body != nil {
					bodies[v.Name.Name] = v.Body
				}
			case *ast.GenDecl:
				for _, spec := range v.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for i, val := range vs.Values {
							if fl, ok := val.(*ast.FuncLit); ok && i < len(vs.Names) {
								bodies[vs.Names[i].Name] = fl.Body
							}
						}
					}
				}
			}
		}
		for name, body := range bodies {
			plain, limited, waitDelay := 0, 0, false
			ast.Inspect(body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.CallExpr:
					switch calleeName(v) {
					case "exec.Command":
						plain++
					case "exec.CommandContext":
						limited++
					}
				case *ast.SelectorExpr:
					if v.Sel.Name == "WaitDelay" {
						waitDelay = true
					}
				}
				return true
			})
			if plain+limited == 0 {
				continue
			}
			seen += plain + limited
			key := f.name + ":" + name
			if plain == 0 && waitDelay {
				continue
			}
			if programStartsDecided[key] != "" {
				used[key] = true
				continue
			}
			if plain > 0 {
				t.Errorf("%s starts a program with exec.Command, so with no time limit: use toolCmd (child_wait.go) or exec.CommandContext with cmd.WaitDelay, or add it to programStartsDecided with the reason", key)
			} else {
				t.Errorf("%s starts a program with a time limit but sets no cmd.WaitDelay: at the limit the wait for its output goes on while anything it started holds the output open. Set cmd.WaitDelay = childWaitDelay, or add it to programStartsDecided with the reason", key)
			}
		}
	}
	for key := range programStartsDecided {
		if !used[key] {
			t.Errorf("%s is in programStartsDecided but starts no program without a limit any more: take it off the list", key)
		}
	}
	if seen < 60 {
		t.Errorf("only %d program starts found: is this test still reading the right folders?", seen)
	}
}

// ---- web requests with no time limit ----
//
// http.Get and its siblings use a client with no time limit and take no context: a server that accepts the connection
// and then says nothing holds the caller for good (the embedding server's health check did, PR 913's "found and left").
func TestNoWebRequestWithoutATimeLimit(t *testing.T) {
	fset, files := guardSource(t)
	for _, f := range files {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				switch calleeName(call) {
				case "http.Get", "http.Post", "http.Head", "http.PostForm":
					t.Errorf("%s: %s has no time limit and takes no context: build the request with http.NewRequestWithContext and a deadline, or use a client with a Timeout", fset.Position(call.Pos()), calleeName(call))
				}
			}
			return true
		})
	}
}

// ---- errors told apart by their text ----
//
// Some code sorts an error by words in its text, because the error crossed the link from a node or came out of a
// library. When the sentence is reworded where it is written, the check stops matching and nothing fails: a build
// that could not be downloaded was held against the build, a model whose server ended was not rolled back. Every text
// that code looks for in an error must still be written somewhere in the source, or be listed as coming from outside.

// errorTextsFromOutside: texts looked for in errors that Go, a library or the system writes, not Outpost.
var errorTextsFromOutside = map[string]string{
	"signal: killed":                   "os/exec, for a program ended by the kernel",
	"TLS handshake timeout":            "net/http",
	"certificate":                      "crypto/x509 and crypto/tls",
	"401":                              "the status in an answer's text",
	"timeout":                          "net and context errors",
	"timed out":                        "net errors and node answers",
	"no common algorithm for host key": "golang.org/x/crypto/ssh",
	"unable to authenticate":           "golang.org/x/crypto/ssh",
}

func TestErrorTextsLookedForAreStillWritten(t *testing.T) {
	fset, files := guardSource(t)
	type want struct {
		text string
		at   token.Position
		lit  *ast.BasicLit
	}
	var wants []want
	isErrText := func(e ast.Expr) bool { // x.Error(), or strings.ToLower(x.Error())
		for {
			call, ok := e.(*ast.CallExpr)
			if !ok {
				return false
			}
			if s, ok := call.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Error" && len(call.Args) == 0 {
				return true
			}
			if calleeName(call) != "strings.ToLower" || len(call.Args) != 1 {
				return false
			}
			e = call.Args[0]
		}
	}
	needles := map[*ast.BasicLit]bool{}
	for _, f := range files {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			switch calleeName(call) {
			case "strings.Contains", "strings.HasPrefix", "strings.HasSuffix":
			default:
				return true
			}
			lit, ok := call.Args[1].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || !isErrText(call.Args[0]) {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			needles[lit] = true
			wants = append(wants, want{s, fset.Position(lit.Pos()), lit})
			return true
		})
	}
	if len(wants) < 8 {
		t.Fatalf("only %d texts found that code looks for in errors: is this test still reading the right folders?", len(wants))
	}
	// Every other string in the source: a text counts as written when one of them holds it.
	var written []string
	for _, f := range files {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && !needles[lit] {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					written = append(written, s)
				}
			}
			return true
		})
	}
	usedOutside := map[string]bool{}
	for _, w := range wants {
		if errorTextsFromOutside[w.text] != "" {
			usedOutside[w.text] = true
			continue
		}
		found := false
		for _, s := range written {
			if strings.Contains(s, w.text) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s looks for %q in an error's text, but no message in the source holds those words any more: the check never matches. Give the error a name and use errors.Is, or put the words back, or list the text in errorTextsFromOutside", w.at, w.text)
		}
	}
	for text := range errorTextsFromOutside {
		if !usedOutside[text] {
			t.Errorf("%q is in errorTextsFromOutside but no code looks for it in an error any more: take it off the list", text)
		}
	}
}

// ---- one error, made twice ----
//
// errNodeAway is asked for with errors.Is. Four places made an error with the same words instead of returning it,
// so the question never saw them. A named error's text may be written only where the name is made.
func TestNamedErrorsAreNotMadeTwice(t *testing.T) {
	fset, files := guardSource(t)
	named := map[string]string{} // text -> "pkg dir\x00name"
	type made struct {
		text, dir string
		at        token.Position
	}
	var all []made
	for _, f := range files {
		dir := filepath.Dir(f.name)
		for _, d := range f.ast.Decls {
			gd, ok := d.(*ast.GenDecl)
			if ok && gd.Tok == token.VAR {
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, v := range vs.Values {
						if call, ok := v.(*ast.CallExpr); ok && calleeName(call) == "errors.New" && len(call.Args) == 1 && i < len(vs.Names) {
							if lit, ok := call.Args[0].(*ast.BasicLit); ok {
								if s, err := strconv.Unquote(lit.Value); err == nil {
									named[dir+"\x00"+s] = vs.Names[i].Name
								}
							}
						}
					}
				}
				continue
			}
			ast.Inspect(d, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 || (calleeName(call) != "errors.New" && calleeName(call) != "fmt.Errorf") {
					return true
				}
				if lit, ok := call.Args[0].(*ast.BasicLit); ok {
					if s, err := strconv.Unquote(lit.Value); err == nil {
						all = append(all, made{s, dir, fset.Position(call.Pos())})
					}
				}
				return true
			})
		}
	}
	if len(named) < 30 {
		t.Fatalf("only %d named errors found: is this test still reading the right folders?", len(named))
	}
	for _, m := range all {
		if name := named[m.dir+"\x00"+m.text]; name != "" {
			t.Errorf("%s makes a new error with the words of %s (%q): errors.Is(err, %s) does not see it. Return %s itself", m.at, name, m.text, name, name)
		}
	}
}

// ---- a saved file read with its error dropped ----
//
// The fault (PR 882, and two more places here): a file is read, the error is dropped, the code goes on as if the file
// were empty and then saves, so a file that could not be read for a moment is replaced by one without its contents.
// State is read with loadItem, loadItems or loadList (state_read.go), which keep a second copy and post a notice.
// A new os.ReadFile whose error is dropped fails here until the file is listed with what makes it harmless.

// droppedReads: file -> how many such reads it has, and why none of them can lose anything.
var droppedReads = map[string]struct {
	n   int
	why string
}{
	"admin.go":                  {1, "the password record of versions before accounts; users.json is read by loadUsers"},
	"agent.go":                  {1, "a project file the agent shows to the model"},
	"projects_finish_review.go": {1, "a changed file shown to the model beside a remark: without it the change alone is shown, and nothing is saved over it"},
	"tasks_exact.go":            {1, "a test file looked at before a fix round: one that cannot be read is left out, and nothing is saved over it"},
	"typed_command_unix.go":     {1, "the Mac service's definition: without it there is no installed node"},
	"node_toolinstall.go":       {1, "apt-get's output, for an error message"},
	"cad.go":                    {1, "shows a model's code; an empty answer when it is gone"},
	"chat_run_files.go":         {1, "a file an earlier answer made, handed to a new run: one that is gone is left out"},
	"catalog_shapes.go":         {1, "a cache of model headers, read again from the source when missing"},
	"clockwatch.go":             {1, "the last seen time; without it the clock counts as not checked"},
	"codeindex.go":              {1, "a project's ignore file, which most projects do not have"},
	"controller_move.go":        {2, "the machine's id and where the controller last ran: unknown means no notice"},
	"controller_tls.go":         {1, "nodes still to be told of a new certificate: repinDone, which may end the handoff, checks first that the list can be read"},
	"controller_toolinstall.go": {1, "the checksum note of a download; without it the file is fetched again"},
	"diagnostics.go":            {1, "freeze reports added to a diagnostics bundle"},
	"doctor.go":                 {1, "outpost doctor reads node.json only to fill in what was not given"},
	"handoff.go":                {1, "a project's own instruction files, which may not exist"},
	"hw.go":                     {1, "/proc/stat"},
	"hw_power.go":               {1, "/sys power zones"},
	"instructions.go":           {1, "a project's own instruction files, which may not exist"},
	"key_copies.go":             {3, "this is the code that compares a key with its second copy and puts it back"},
	"llama_settled.go":          {1, "which llama.cpp builds have proved themselves: worked out again by use"},
	"localusage.go":             {1, "counts of local use for the Usage page"},
	"model_use.go":              {1, "when each model was last used; logged, and counted again from now"},
	"model_verify.go":           {1, "when the store was last checked: unknown means check now"},
	"node.go":                   {1, "re-reads the fingerprint after outpost repin; the one in memory stays otherwise"},
	"node_control.go":           {1, "keeps the previous node.json beside the new one while it is saved"},
	"node_events.go":            {1, "the nodes' History lists"},
	"node_health.go":            {1, "the nodes' health counts"},
	"node_mcp.go":               {1, "the note of an installed connector program; without it the program is installed again"},
	"node_moecheck.go":          {1, "speed check results, measured again when missing"},
	"node_speccheck.go":         {1, "speed check results, measured again when missing"},
	"node_gpulook.go":           {1, "the graphics cards the node had last, written again at the next look that finds one"},
	"node_verify.go":            {2, "model check stamps, checked again when missing"},
	"node_vllm.go":              {1, "which vLLM version is current; none means install or pick the newest"},
	"placement.go":              {1, "the placement log shown on the Nodes page"},
	"procstats.go":              {1, "/proc/self/statm"},
	"loadprogress_linux.go":     {2, "a process's counters in /proc: unread counts as not measured"},
	"projects.go":               {1, "the save before this one, only to see whether a secret was taken out"},
	"projects_chat.go":          {1, "the project conversation of versions before 1.0, copied into a chat once"},
	"safemode.go":               {1, "start times for the crash-loop check: a damaged file counts as no history"},
	"scorecard.go":              {1, "the model scorecard, filled again by tasks"},
	"projects_ci_resume.go":     {1, "the note of a watch, removed unless it is another watch's"},
	"sessions.go":               {1, "sign-ins of an older version, moved once"},
	"share_mount.go":            {2, "copies a system file aside before replacing it (the read that the new text is built from is checked), and /proc/self/mounts"},
	"stash.go":                  {2, "the search index of an Artifacts folder, built again from its files"},
	"state_read.go":             {1, "this is the code that keeps the second copy"},
	"stats.go":                  {2, "before and after of a changed file, for the line counts on a task"},
	"tasks_rounds.go":           {1, "a round's file list; an empty one means every file is new"},
	"update.go":                 {1, "the pinned version; none means not pinned"},
	"users.go":                  {2, "shows the audit log"},
	"watchdog.go":               {1, "which freeze report was already told about"},
	"crash.go":                  {1, "which crash report was already told about"},
}

var droppedReadRe = regexp.MustCompile(`, *_ *:?= *os\.ReadFile\(|:?= os\.ReadFile\([^;\n]*\); err == nil`)

func TestNoNewFileReadWithItsErrorDropped(t *testing.T) {
	_, files := guardSource(t)
	seen := map[string]bool{}
	for _, f := range files {
		if strings.Contains(f.name, "/") {
			continue // the other packages read no state of their own this way
		}
		n := len(droppedReadRe.FindAll(f.src, -1))
		want, listed := droppedReads[f.name]
		if listed {
			seen[f.name] = true
		}
		switch {
		case n > want.n:
			t.Errorf("%s reads %d file(s) and drops the error (%d listed): a file that could not be read must not count as empty and then be saved over. Use loadItem, loadItems or loadList for state, check the error (os.IsNotExist is the only one that means empty), or list the read in droppedReads with what makes it harmless", f.name, n, want.n)
		case n < want.n:
			t.Errorf("%s has %d such read(s), droppedReads lists %d: bring the list up to date", f.name, n, want.n)
		}
	}
	for name := range droppedReads {
		if !seen[name] {
			t.Errorf("%s is in droppedReads but is not a source file any more: take it off the list", name)
		}
	}
}
