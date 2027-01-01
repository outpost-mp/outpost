package main

// Git for projects: clone at creation, one commit per finished round, optional push and
// optional pull request (projects_hosts.go). It runs the `git` command on the controller and works with any
// HTTPS or SSH remote.
//
// Credentials are stored encrypted (secret.key). An HTTPS token is sent as an
// Authorization header through git's environment-based config (never in the URL, on the command
// line or in .git/config; an address with a login in it is refused, see gitURLHasLogin). An SSH key is written to a 0600 temp file for the one command.
// Output is scrubbed of the token before it is logged or shown.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"outpost/internal/netguard"
)

// allowLocalGit lets tests clone from a local bare repository. Never set in production:
// a file:// or path remote would let a project read files off the controller.
var allowLocalGit = false

const defaultGitBranch = "outpost"

var scpLike = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^\s]+$`)

func validGitURL(u string) bool {
	if u == "" || strings.ContainsAny(u, " \t\r\n\x00") || strings.HasPrefix(u, "-") {
		return false
	}
	if gitURLHasLogin(u) {
		return false
	}
	if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "ssh://") || scpLike.MatchString(u) {
		return true
	}
	return allowLocalGit
}

// gitURLHasLogin reports an address that carries a login: any user part in an https:// address
// (a token is often pasted there, with or without a name), a password in an ssh:// one, or an
// address of those kinds that cannot be read. Such an address would put the secret on git's command
// line, in .git/config and in project.json, and show it to everyone the project is shared with; the
// token belongs in its own field, which is stored encrypted.
func gitURLHasLogin(u string) bool {
	isHTTPS, isSSH := strings.HasPrefix(u, "https://"), strings.HasPrefix(u, "ssh://")
	if !isHTTPS && !isSSH {
		return false
	}
	pu, err := url.Parse(u)
	if err != nil {
		return true
	}
	if pu.User == nil {
		return false
	}
	_, hasPw := pu.User.Password()
	return isHTTPS || hasPw
}

var branchOK = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

func validBranch(b string) bool {
	return b != "" && len(b) <= 200 && branchOK.MatchString(b) && !strings.HasPrefix(b, "-") && !strings.HasPrefix(b, "/") &&
		!strings.HasSuffix(b, "/") && !strings.HasSuffix(b, ".") && !strings.HasSuffix(b, ".lock") && !strings.Contains(b, "..") && !strings.Contains(b, "//")
}

// gitWaitDelay is how long git's output is still read after git was ended at its time limit.
var gitWaitDelay = 5 * time.Second

// gitKeyDir holds a project's deploy key while one git command uses it.
func (c *Controller) gitKeyDir() string { return filepath.Join(c.dataDir, "git-keys") }

// sweepGitKeys removes keys a killed controller left behind. Called once at the start, before any git command.
func (c *Controller) sweepGitKeys() { _ = os.RemoveAll(c.gitKeyDir()) }

// gitTalksToRemote reports whether a git command line connects to the remote, and so needs the login.
func gitTalksToRemote(args []string) bool {
	switch gitWord(args) {
	case "clone", "fetch", "pull", "push", "ls-remote", "remote", "submodule":
		return true
	}
	return false
}

// gitWord is the command word of a git command line, after git's own options.
func gitWord(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-c" || a == "-C" {
			i++ // its value
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

// git runs one git command for a project in dir and returns its combined output.
func (c *Controller) git(ctx context.Context, p *Project, dir string, args ...string) (string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", errors.New("git is not installed on the controller (install it, for example: sudo apt install git)")
	}
	p.mu.Lock()
	user, tokEnc, keyEnc := p.GitUser, p.GitTokenEnc, p.GitKeyEnc
	p.mu.Unlock()
	token, _ := c.decrypt(tokEnc)
	token = strings.TrimSpace(token)
	keyFile := ""
	// The deploy key is written out only for a command that talks to the remote, and into a folder of the
	// controller's own that is emptied at every start: a controller killed in the middle of a long clone used to
	// leave the key readable in the system's temporary folder for good.
	if key, _ := c.decrypt(keyEnc); strings.TrimSpace(key) != "" && gitTalksToRemote(args) {
		if err := os.MkdirAll(c.gitKeyDir(), 0o700); err != nil {
			return "", err
		}
		kf, err := os.CreateTemp(c.gitKeyDir(), "key-*")
		if err != nil {
			return "", err
		}
		defer os.Remove(kf.Name())
		_ = kf.Chmod(0o600)
		_, _ = kf.WriteString(key)
		kf.Close()
		keyFile = kf.Name()
	}
	if netguard.On() {
		if h := gitRemoteHost(p.GitURL); h != "" {
			if err := netguard.CheckHost(ctx, h); err != nil {
				return "", err
			}
		}
	}
	env := gitEnv(os.Environ(), p.dir, user, token, keyFile, dir)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, env
	// git talks to the server through a helper of its own (git-remote-https, ssh) that holds git's output too. Ending
	// git at the time limit left the helper, and the wait for the output went on for as long as a silent server kept the
	// helper: the task's place in its project stayed taken. The whole group is ended, and the output is given up
	// shortly after.
	setProcGroup(cmd)
	cmd.WaitDelay = gitWaitDelay
	out, err := cmd.CombinedOutput()
	s := string(out)
	if token != "" {
		s = strings.ReplaceAll(s, token, "***")
	}
	s = strings.TrimSpace(s)
	if err != nil {
		if ctx.Err() != nil {
			killProcGroup(cmd) // a helper that did not end when asked
			return s, fmt.Errorf("git %s timed out", gitWord(args))
		}
		msg := firstLine(lastGitLines(s, 3), 400)
		if why := gitRefusal(s, token != "", keyFile != ""); why != "" {
			return s, fmt.Errorf("%s (git %s said: %s)", why, gitWord(args), msg)
		}
		return s, fmt.Errorf("git %s failed: %s", gitWord(args), msg)
	}
	return s, nil
}

// gitRefusal says in plain words why a git server turned a command away, or "" when git's own words say it best.
func gitRefusal(out string, token, key bool) string {
	has := func(s ...string) bool {
		return slices.ContainsFunc(s, func(x string) bool { return strings.Contains(out, x) })
	}
	switch {
	case !token && !key && has("Permission denied (publickey", "could not read Username"):
		return "The server wants a sign-in, and this project has no token or SSH key of its own: paste a token or deploy key under the project's settings, Repository"
	case token && has("could not read Username", "Authentication failed", "Invalid username or token", "returned error: 401"):
		return "The server did not accept the token. Check that all of it was pasted and that it has not expired or been removed; a new one can be saved under the project's settings, Repository"
	case token && has("Write access to repository not granted", "returned error: 403", "You are not allowed to push"):
		return "The token is not allowed to do this. It needs read and write access to this repository's contents: change that on the server, or save another token under the project's settings, Repository"
	case has("Repository not found") || has("repository '") && has("' not found"):
		return "There is no repository at that address, or the token cannot see it. Check the address and that the token was given this repository"
	case key && has("Permission denied (publickey"):
		return "The server did not accept the SSH key. Add its public half to the repository as a deploy key, with write access if Outpost should push"
	}
	return ""
}

// gitEnvKeep are the variables of the controller's own environment that git
// may see in any project: where programs are, the proxy, the
// certificate store, and what Windows needs to start a program at all.
var gitEnvKeep = map[string]bool{"PATH": true, "LANG": true, "HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "GIT_SSL_CAINFO": true, "SYSTEMROOT": true, "SYSTEMDRIVE": true, "TEMP": true, "TMP": true, "TMPDIR": true,
	"PATHEXT": true, "COMSPEC": true, "WINDIR": true, "PROGRAMFILES": true, "PROGRAMDATA": true}

// gitEnv builds the environment for one git call in the project stored in dir.
//
// No project may borrow the identity of the account the controller runs as:
// not its SSH keys or agent, not its saved git logins, not its ~/.gitconfig.
// So the environment is built from a short allow-list, HOME points into the
// project's own folder, the global config is switched off and ssh is told to
// offer no identity but the project's own key. This holds for admins' projects
// too: a project needs its own token or key (Settings of the project, "Connect
// git"). For everyone: no prompts, no hooks, no file-system monitor program,
// only https and ssh remotes.
func gitEnv(base []string, dir, user, token, keyFile string, work ...string) []string {
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if gitEnvKeep[strings.ToUpper(k)] {
			env = append(env, kv)
		}
	}
	home := filepath.Join(dir, ".githome")
	_ = os.MkdirAll(home, 0o700)
	env = append(env, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ASKPASS=", "SSH_ASKPASS=")
	protocols := "https:ssh"
	if allowLocalGit {
		protocols += ":file"
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL="+protocols, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C")

	// Per-call config. Hooks and the fsmonitor setting can name programs, and
	// a repo's files are written by models and by people the project is shared
	// with, so neither may run on the controller.
	// core.symlinks=false: git writes a link in the repository as a small plain file holding the link's
	// target, as it does on file systems without links. A link in a cloned repository could point at any
	// file or folder of the controller, and everything that reads or copies the repository would follow it.
	cfg := [][2]string{{"core.hooksPath", os.DevNull}, {"core.fsmonitor", "false"}, {"credential.helper", ""}, {"core.symlinks", "false"},
		{"core.fsync", "all"}, {"core.fsyncMethod", "batch"}} // also what git leaves to the system by default, such as the index: a power cut must not leave a repository git refuses. In a batch, thousands of new files cost one flush instead of one each
	// A data folder that was copied to this machine by another account (a move, a restore by hand) has repositories
	// git calls unsafe and refuses to open. They are the controller's own, inside its data folder, so the one this
	// call works in is named as safe; nothing else is. (git 2.38 and newer read this from here; older ones only from
	// the account's own settings, which Outpost keeps away from git.)
	for _, w := range work {
		if abs, err := filepath.Abs(w); err == nil && w != "" {
			cfg = append(cfg, [2]string{"safe.directory", filepath.ToSlash(abs)})
			if real, err := filepath.EvalSymlinks(abs); err == nil && real != abs { // git goes by the folder's real path
				cfg = append(cfg, [2]string{"safe.directory", filepath.ToSlash(real)})
			}
		}
	}
	if token != "" {
		if user == "" {
			user = "x-access-token"
		}
		auth := base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
		cfg = append(cfg, [2]string{"http.extraHeader", "Authorization: Basic " + auth})
	}
	env = append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(cfg)))
	for i, kv := range cfg {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
	}

	// -F: the account's ~/.ssh/config is found through passwd, not $HOME, and could add its own keys or a ProxyCommand.
	// git runs this line through a shell, so both paths are quoted for it: the macOS data folder
	// ("/Library/Application Support/...") has a space, and the shell would eat the backslashes of a
	// Windows path, so those are given with forward slashes. UserKnownHostsFile takes a list of files split
	// at spaces, so its value also carries ssh's own double quotes.
	ssh := "ssh -F " + os.DevNull + " -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o " +
		shellQuote(`UserKnownHostsFile="`+filepath.ToSlash(filepath.Join(dir, "known_hosts"))+`"`)
	switch {
	case keyFile != "":
		ssh += " -i " + shellQuote(filepath.ToSlash(keyFile)) + " -o IdentitiesOnly=yes -o IdentityAgent=none"
	default:
		ssh += " -o IdentitiesOnly=yes -o IdentityFile=none -o IdentityAgent=none"
	}
	return append(env, "GIT_SSH_COMMAND="+ssh)
}

func lastGitLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// cloneProject clones p.GitURL into the project's repo and checks out the working branch. A working branch the
// remote does not have yet starts from p.GitBase, the branch pull requests go to; empty means the remote's default branch.
func (c *Controller) cloneProject(ctx context.Context, p *Project) error {
	if gitURLHasLogin(p.GitURL) {
		return errors.New("the git URL must not have a name, token or password in it: put the token in the HTTPS token box, where it is stored encrypted")
	}
	if !validGitURL(p.GitURL) {
		return errors.New("the git URL must start with https:// or ssh:// (or be user@host:path)")
	}
	if p.GitBranch == "" {
		p.GitBranch = defaultGitBranch
	}
	if !validBranch(p.GitBranch) {
		return errors.New("that branch name is not valid")
	}
	if p.GitBase != "" && !validBranch(p.GitBase) {
		return errors.New("that base branch name is not valid")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if _, err := c.git(ctx, p, p.dir, "clone", "--quiet", "--", p.GitURL, p.repoDir()); err != nil {
		return err
	}
	defer flattenRepoLinks(p.repoDir()) // git made none (core.symlinks is off); this is the second lock on the same door
	from := []string{}                  // where a new working branch starts; nothing: the default branch, which the clone checked out
	if p.GitBase == "" {
		base, err := c.git(ctx, p, p.repoDir(), "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return err
		}
		p.GitBase = strings.TrimSpace(base)
	} else {
		if _, err := c.git(ctx, p, p.repoDir(), "rev-parse", "--verify", "-q", "refs/remotes/origin/"+p.GitBase); err != nil {
			return noBaseErr(p.GitBase)
		}
		from = append(from, "--no-track", "origin/"+p.GitBase)
	}
	if _, err := c.git(ctx, p, p.repoDir(), "rev-parse", "--verify", "-q", "refs/remotes/origin/"+p.GitBranch); err == nil {
		_, err = c.git(ctx, p, p.repoDir(), "checkout", "--quiet", "-B", p.GitBranch, "origin/"+p.GitBranch)
		return err
	}
	_, err := c.git(ctx, p, p.repoDir(), append([]string{"checkout", "--quiet", "-B", p.GitBranch}, from...)...)
	return err
}

func noBaseErr(base string) error {
	return fmt.Errorf("the repository has no branch called %s to use as the base branch", base)
}

// findBase looks on the remote for the branch a person chose as the project's base and fetches it, so that a wrong
// name is refused before it is saved. An empty name asks for the remote's default branch.
func (c *Controller) findBase(ctx context.Context, p *Project, base string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if base == "" {
		out, err := c.git(ctx, p, p.repoDir(), "ls-remote", "--symref", "origin", "HEAD")
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(out, "\n") {
			if ref, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
				base, _, _ = strings.Cut(ref, "\t")
				break
			}
		}
		if base == "" {
			return "", errors.New("the repository does not say which branch is its default: give the base branch by name")
		}
	}
	if !validBranch(base) {
		return "", errors.New("that base branch name is not valid")
	}
	out, err := c.git(ctx, p, p.repoDir(), "ls-remote", "--heads", "origin", "refs/heads/"+base)
	if err != nil {
		return "", err
	}
	if !strings.Contains(out, "refs/heads/"+base) {
		return "", noBaseErr(base)
	}
	_, err = c.git(ctx, p, p.repoDir(), "fetch", "--quiet", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base)
	return base, err
}

// moveToBase starts the working branch again from a newly chosen base, when nothing can be lost by it: no task works
// in the project, there is nothing uncommitted, the remote has no such branch, and every commit on it is in the base it
// started from. It reports whether the branch now starts from the new base.
func (c *Controller) moveToBase(ctx context.Context, p *Project, was, base string) bool {
	select {
	case p.slot <- struct{}{}:
		defer func() { <-p.slot }()
	default:
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	p.mu.Lock()
	branch := p.GitBranch
	p.mu.Unlock()
	repo := p.repoDir()
	if cur, err := c.git(ctx, p, repo, "symbolic-ref", "--short", "HEAD"); err != nil || strings.TrimSpace(cur) != branch || branch == was || branch == base {
		return false
	}
	if st, err := c.git(ctx, p, repo, "status", "--porcelain"); err != nil || st != "" {
		return false
	}
	if out, err := c.git(ctx, p, repo, "ls-remote", "--heads", "origin", "refs/heads/"+branch); err != nil || out != "" {
		return false
	}
	if _, err := c.git(ctx, p, repo, "merge-base", "--is-ancestor", "HEAD", "refs/remotes/origin/"+was); err != nil {
		return false
	}
	_, err := c.git(ctx, p, repo, "checkout", "--quiet", "--no-track", "-B", branch, "refs/remotes/origin/"+base)
	return err == nil
}

// roundRequest is the user's request that started the task's current round.
func roundRequest(t *Task) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	req := t.Prompt
	for _, m := range t.Messages {
		if m.Round == t.Round && m.Role == "user" && m.Kind == "text" && !m.Superseded {
			req = m.quotesLeftOut() // other people's comments stay out of the commit and the pull request
			break
		}
	}
	return strings.TrimSpace(req)
}

// exportRound commits what the finished round wrote and, if the project asks for it, pushes and
// opens a pull request. Problems are logged on the task; they never fail it, and the commit stays
// in the project's repo either way. It says whether the checks on a new push are now watched.
func (c *Controller) exportRound(t *Task, p *Project) (watching bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer func() { cancel() }()
	t.mu.Lock()
	round, id, fixFor := t.Round, t.ID, t.FixFor
	t.mu.Unlock()
	req := roundRequest(t)
	if fixFor != "" {
		req = fixFor + "\n\nThe task it belongs to: " + req
	}
	msg := strings.ToValidUTF8(firstLine(req, 72), "") // the cut may fall inside a letter
	if len(req) > len(msg) {
		body := req
		if len(body) > 4000 {
			body = clipBytes(body, 4000) + "…"
		}
		msg += "\n\n" + body
	}
	msg += fmt.Sprintf("\n\nOutpost task %s, round %d", id, round)
	note := func(level, f string, a ...any) {
		t.logf(level, f, a...)
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: fmt.Sprintf(f, a...)})
	}
	run := func(args ...string) (string, error) { return c.taskGit(ctx, p, t, args...) }
	p.mu.Lock()
	branch, base, push, pr := p.GitBranch, p.GitBase, p.GitPush, p.GitPR
	p.mu.Unlock()
	if t.GitBranch != "" {
		branch, base = t.GitBranch, t.GitBase
	}
	t.mu.Lock()
	taskOwner := t.Owner
	t.mu.Unlock()
	var author []string
	if push && owns(taskOwner, p.Owner) {
		if who := c.tokenOwner(ctx, p); who != "" {
			author = []string{"--author=" + who}
		}
	}
	commit := func() (sha string, ok bool) {
		p.gitMu.Lock()
		defer p.gitMu.Unlock()
		cancel()
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Minute) // the wait for other tasks' fetches does not count
		clearTreeLocks(p, t)
		if c.halfMerged(p, t) {
			note("warn", "Git export: nothing was committed, because a merge in this repository was cut off and could not be taken back.")
			return "", false
		}
		if held, err := c.holdLosses(ctx, t); err != nil {
			note("warn", "Git export: nothing was committed, because Outpost could not see what the change removes: %v", err)
			return "", false
		} else if held {
			t.mu.Lock()
			what := lossText(t.Losses)
			t.mu.Unlock()
			note("warn", "Not committed: %s. Look at the changes, then commit it anyway, undo the request, or ask for a change.", what)
			return "", false
		}
		wanted := t.wantedNow()
		unlinkEditedLinks(run, t.repoDir())
		if _, err := run("add", "-A"); err != nil {
			note("warn", "Git export: %v", err)
			return "", false
		}
		if st, err := run("status", "--porcelain"); strings.TrimSpace(st) == "" {
			if err == nil {
				t.wantedDone(wanted)
			}
			if push && owns(taskOwner, p.Owner) && c.waitingCommits(ctx, p, t, branch, base) {
				note("info", "Git export: nothing changed this round, but an earlier commit was not pushed yet.")
				sha, _ = run("rev-parse", "--short", "HEAD")
				return sha, true
			}
			note("info", "Git export: nothing changed this round, so no commit.")
			return "", false
		}
		if _, err := run(append(append(append([]string{}, gitWho...), "commit", "--quiet", "-m", msg), author...)...); err != nil {
			note("warn", "Git export: %v", err)
			return "", false
		}
		t.wantedDone(wanted)
		sha, _ = run("rev-parse", "--short", "HEAD")
		return sha, true
	}
	sha, ok := commit()
	if !ok {
		return false
	}
	if (push || pr) && !owns(taskOwner, p.Owner) { // the stored git token is the owner's identity: nobody else's task uses it
		note("info", "Committed %s. Not pushed: only the project owner's tasks push to git.", sha)
		return false
	}
	if !push {
		note("info", "Committed %s to branch %s (push is off for this project).", sha, branch)
		return false
	}
	t.setPushing(true)
	defer func() {
		if p := recover(); p != nil {
			defer crashAfterCleanup("exportRound", p)()
		}
		t.setPushing(false)
	}()
	pushed := "" // set when what was pushed is a merge with the base, not simply HEAD
	err := t.tryAgain(ctx, "take the push", func(err error) bool { return gitMayPass.MatchString(err.Error()) }, func() error { return c.pushRound(ctx, p, t, branch) })
	if refused, ok := errors.AsType[workflowRefusal](err); ok {
		pushed, err = c.pushWithBase(t, p, round, branch, base, refused)
		func() { // the tests may have used up the time; a function of its own, or vet sees a lost cancel
			cancel()
			ctx, cancel = context.WithTimeout(context.Background(), 10*time.Minute)
		}()
	}
	if err != nil {
		t.gitFailed("push", "Committed %s but the push failed: %v", sha, err)
		return false
	}
	t.setGitRetry("")
	p.mu.Lock()
	p.LastPush = time.Now().UTC().Format(time.RFC3339)
	p.mu.Unlock()
	_ = p.save()
	if pushed != "" {
		sha = pushed[:min(8, len(pushed))]
	}
	note("info", "Committed %s and pushed it to branch %s.", sha, branch)
	if full, err := run("rev-parse", firstNonEmpty(pushed, "HEAD")); err == nil && pr {
		defer func(sha string) {
			if v, _ := ciWatching.Load(t.ID); v != sha { // else it is only the pull request that was missing
				go c.watchCI(t, p, sha, round)
			}
		}(strings.TrimSpace(full))
		watching = true
	}
	if pr {
		t.mu.Lock()
		open, title := t.PR, t.Title
		t.mu.Unlock()
		if t.GitBranch == "" {
			title = "" // the branch is every task's
			p.mu.Lock()
			open = p.LastPR
			p.mu.Unlock()
		}
		if u, err := c.openPull(ctx, p, t, pullRequest{Head: branch, Base: base, Title: firstNonEmpty(fixFor, title, firstLine(req, 100)), Body: pullRequestBody(t, req)}); err != nil {
			t.gitFailed("pull", "Pull request: %v", err)
		} else if u != "" && u != open {
			if t.GitBranch != "" {
				t.mu.Lock()
				t.PR = u
				t.MergedSHA, t.BaseWatch = "", nil
				t.saveLocked()
				t.mu.Unlock()
			}
			p.mu.Lock()
			p.LastPR = u
			p.mu.Unlock()
			_ = p.save()
			note("info", "Pull request: %s", u)
		}
	}
	c.finishSay(t, p)
	return watching
}

// githubRepoOf returns owner/repo for a github.com remote URL.
func githubRepoOf(raw string) (string, bool) {
	raw = strings.TrimSuffix(strings.TrimSpace(raw), "/")
	var path string
	switch {
	case strings.HasPrefix(raw, "git@github.com:"):
		path = strings.TrimPrefix(raw, "git@github.com:")
	default:
		u, err := url.Parse(raw)
		if err != nil || (u.Host != "github.com" && u.Host != "www.github.com") {
			return "", false
		}
		path = strings.TrimPrefix(u.Path, "/")
	}
	path = strings.TrimSuffix(path, ".git")
	if parts := strings.Split(path, "/"); len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return path, true
}

type pullRequest struct{ Head, Base, Title, Body string }

// pullRequestBody says what a reader of the pull request wants to know first: what was done, what was asked, and how
// the tests went.
func pullRequestBody(t *Task, request string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	if t.FixFor != "" {
		b.WriteString(t.FixFor + ". They failed once that pull request was merged.\n\n")
	} else if t.Plan != nil {
		if s := strings.TrimSpace(firstNonEmpty(t.Plan.Note, t.Plan.Summary)); s != "" {
			b.WriteString(clip(s, 3000) + "\n\n")
		}
	}
	b.WriteString("**Asked for**\n\n> " + strings.ReplaceAll(clip(strings.TrimSpace(request), 6000), "\n", "\n> ") + "\n\n**Tests:** ")
	cmd := ""
	if t.Plan != nil && strings.TrimSpace(t.Plan.TestCommand) != "" && !strings.ContainsAny(t.Plan.TestCommand, "`\n") {
		cmd = " (`" + clip(strings.TrimSpace(t.Plan.TestCommand), 300) + "`)"
	}
	switch t.TestStatus {
	case "passed":
		b.WriteString("passed" + cmd)
	case "failing":
		b.WriteString("still failing" + cmd)
	default:
		b.WriteString("not run")
	}
	if t.BeforeNote != "" && (t.TestStatus == "passed" || t.TestStatus == "failing") {
		b.WriteString("\n\n" + t.BeforeNote)
	}
	b.WriteString("\n\n---\nOpened by [Outpost](https://github.com/outpost-mp/outpost) for task " + t.ID + ".")
	return b.String()
}

var scpHost = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):`)

// gitRemoteHost is the host of a git remote (https, ssh or scp-like), or "" for a local path.
func gitRemoteHost(u string) string {
	if strings.Contains(u, "://") {
		if pu, err := url.Parse(u); err == nil {
			return pu.Hostname()
		}
		return ""
	}
	if m := scpHost.FindStringSubmatch(u); m != nil {
		return m[1]
	}
	return ""
}

// flattenRepoLinks replaces every link in a project's repository (outside .git) with a plain file that
// holds the link's target, which is how git itself stores a link when core.symlinks is off, so git sees
// no change. Anything else that is not a file or a folder (a pipe, a device) is removed. It returns how
// many entries it changed. Repositories cloned before core.symlinks was switched off may hold real
// links; loadProjects runs this once over each of them.
func flattenRepoLinks(repo string) int {
	n := 0
	_ = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case p == repo: // the folder itself is never replaced
		case d.Type().IsRegular():
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				target = ""
			}
			// The new file is renamed over the link, so the link itself is replaced and never followed.
			if writeFileAtomic(p, []byte(target), 0o644) != nil {
				_ = os.Remove(p)
			}
			n++
		default:
			_ = os.Remove(p)
			n++
		}
		return nil
	})
	return n
}

// unlinkEditedLinks runs before a round is staged. With core.symlinks off git keeps treating the plain
// file at a link's path as that link, so a file a task rewrote there would be committed as a link whose
// target is the whole new text. Every tracked link whose file no longer matches is dropped from the
// index (the file stays), and the "add -A" that follows stages it as an ordinary file.
func unlinkEditedLinks(run func(...string) (string, error), repo string) {
	out, err := run("ls-files", "-s", "-z")
	if err != nil {
		return
	}
	var links []string
	for _, e := range strings.Split(out, "\x00") {
		// "<mode> <hash> <stage>\t<path>"
		meta, path, ok := strings.Cut(e, "\t")
		if ok && strings.HasPrefix(strings.TrimLeft(meta, "\n"), "120000 ") && path != "" {
			links = append(links, path)
		}
	}
	for len(links) > 0 {
		n := min(len(links), 200)
		batch := links[:n]
		links = links[n:]
		changed, err := run(append([]string{"diff", "--name-only", "-z", "--"}, batch...)...)
		if err != nil {
			continue
		}
		var edited []string
		for _, f := range strings.Split(changed, "\x00") {
			if f = strings.TrimLeft(f, "\n"); f != "" {
				if st, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(f))); err == nil && st.Mode().IsRegular() {
					edited = append(edited, f)
				}
			}
		}
		if len(edited) > 0 {
			_, _ = run(append([]string{"rm", "--cached", "--quiet", "--"}, edited...)...)
		}
	}
}

// dropGitLocks removes the lock files a git command leaves in a repository when it is killed half
// way (a power cut, or the service manager ending the whole group): index.lock, HEAD.lock and the
// locks of branches. With one left, every later `git add` or commit fails with "index.lock: File
// exists" and nothing is committed or pushed again. Only at start-up, before any git command of
// this run, and not when this process took the place of a running controller (an update or a
// rollback, replacedRunningEnv): a git command the old one started lives on through that and may
// still hold its lock. It returns how many it removed.
// replacedRunningEnv is set for a process that replaced a running controller in place (relaunch_unix.go,
// relaunch_windows.go).
// A start by the service manager has a fresh environment without it.
const replacedRunningEnv = "OUTPOST_REPLACED_RUNNING"

func dropGitLocks(repo string) int {
	git := filepath.Join(repo, ".git")
	if st, err := os.Lstat(git); err != nil || !st.IsDir() || os.Getenv(replacedRunningEnv) != "" {
		return 0
	}
	n := 0
	drop := func(path string) {
		if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && os.Remove(path) == nil {
			n++
		}
	}
	for _, name := range []string{"index.lock", "HEAD.lock", "config.lock", "packed-refs.lock", "packed-refs.new", "shallow.lock"} {
		drop(filepath.Join(git, name))
	}
	trees, _ := os.ReadDir(filepath.Join(git, "worktrees")) // the tasks' copies (projects_trees.go)
	for _, tr := range trees {
		drop(filepath.Join(git, "worktrees", tr.Name(), "index.lock"))
		drop(filepath.Join(git, "worktrees", tr.Name(), "HEAD.lock"))
	}
	_ = filepath.WalkDir(filepath.Join(git, "refs"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".lock") {
			drop(path)
		}
		return nil
	})
	return n
}
