package main

// Slash commands in chat (cluster_tools.go): the person types /status, /tasks, /unload node05 and the cluster
// tools run at once, with no model involved. The typed command is the person's OK, so there is no ask card.
// The command and its result stay in the conversation as a user message and an answer marked Cmd, so the
// model sees them as context on the next turn. /load runs here too (the browser opens the Load dialog when no model
// is named, and sends a plain "load X on node" line as /load); a load that downloads, removes files or replaces the
// loaded model still shows a card, so /load runs in the background while the card waits.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
)

type chatCommand struct {
	Name  string `json:"name"`
	Args  string `json:"args,omitempty"` // hint, such as "<task> [path]"
	Desc  string `json:"desc"`
	Admin bool   `json:"admin,omitempty"`
	Tool  string `json:"-"` // the cluster tool it calls
}

var chatCommands = []chatCommand{
	{"status", "", "Nodes, loaded models, running tasks", false, "cluster_status"},
	{"models", "", "Library models and where each is loaded", false, "list_models"},
	{"tasks", "", "Your recent tasks", false, "list_tasks"},
	{"task", "<id>", "One task: questions, plan, progress", false, "task_status"},
	{"files", "<task> [path]", "A task's files, or one file", false, "task_files"},
	{"start", "<request>", "Start a task with the local planner", false, actStartTask},
	{"load", "<model> on <node>", "Load a model on a node", true, actLoadModel},
	{"unload", "<node>", "Unload a node's model", true, actUnload},
	{"ssh", "<server> <command>", "Run a command on a saved SSH server", true, toolSSHRun},
}

// commandsFor is the list this person sees: admin-only commands are left out for everyone else.
func commandsFor(u *User) []chatCommand {
	var out []chatCommand
	for _, cmd := range chatCommands {
		if !cmd.Admin || u.isAdmin() {
			out = append(out, cmd)
		}
	}
	return out
}

func commandHelp(u *User) string {
	var sb strings.Builder
	sb.WriteString("Commands you can type:\n")
	for _, cmd := range commandsFor(u) {
		fmt.Fprintf(&sb, "/%s %s - %s\n", cmd.Name, cmd.Args, cmd.Desc)
	}
	return strings.TrimSpace(sb.String())
}

// splitCommand is the name of a typed command, in lower case and without the "/", and what follows it.
func splitCommand(text string) (name, rest string) {
	line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/"))
	if i := strings.IndexFunc(line, unicode.IsSpace); i >= 0 {
		line, rest = line[:i], strings.TrimSpace(line[i:])
	}
	return strings.ToLower(line), rest
}

// runCommand runs a typed command as the chat's owner and returns the text to show.
func (c *Controller) runCommand(r *http.Request, ch *Chat, text string) string {
	name, rest := splitCommand(text)
	var cmd *chatCommand
	for i := range chatCommands {
		if chatCommands[i].Name == name {
			cmd = &chatCommands[i]
		}
	}
	ct := c.newClusterTools(ch.ID, ch.ProjectID == "", "")
	if ct == nil {
		return "This conversation's owner has no active account, so commands cannot run."
	}
	if cmd == nil || cmd.Tool == "" {
		return "There is no command /" + name + ".\n" + commandHelp(ct.user)
	}
	if cmd.Admin && !ct.admin {
		return "Only an admin can use /" + name + "."
	}
	// A command that changes something runs only for the person whose chat it is: an admin who opened someone
	// else's chat by its address would otherwise start work under that person's name.
	if u := c.me(r); (name == "start" || name == "load" || name == "unload") && (u == nil || !owns(u.ID, ch.Owner)) {
		return "/" + name + " works only in your own chat."
	}
	args := map[string]any{}
	missing := func(what string) string { return "Usage: /" + name + " " + cmd.Args + "  (" + what + ")" }
	switch name {
	case "tasks":
		if rest != "" {
			args["limit"] = rest
		}
	case "task":
		if rest == "" {
			return missing("a task id from /tasks")
		}
		args["task_id"] = rest
	case "files":
		id, p, _ := strings.Cut(rest, " ")
		if id == "" {
			return missing("a task id, then optionally a file path")
		}
		args["task_id"], args["path"] = id, strings.TrimSpace(p)
	case "start":
		if ch.ProjectID != "" {
			return "In a project conversation, ask the planner to start the task, or use the Task button."
		}
		if rest == "" {
			return missing("what to build or change")
		}
		args["prompt"] = rest
	case "load":
		i := strings.LastIndex(strings.ToLower(rest), " on ")
		if i <= 0 || strings.TrimSpace(rest[i+4:]) == "" {
			return missing("a model, then on and a node name")
		}
		args["model"], args["node"] = strings.TrimSpace(rest[:i]), strings.TrimSpace(rest[i+4:])
	case "unload":
		if rest == "" {
			return missing("a node name from /status")
		}
		args["node"] = rest
	case "ssh":
		// The person typing must be the chat's owner and an admin, and the chat a plain one: the run is recorded
		// under the owner's name and its output stays in their history.
		if u := c.me(r); u == nil || !u.isAdmin() || !owns(u.ID, ch.Owner) || ch.ProjectID != "" {
			return "/ssh works only in an admin's own chat, outside projects."
		}
		server, command, _ := strings.Cut(rest, " ")
		if server == "" || strings.TrimSpace(command) == "" {
			return missing("a saved server's name, then the command")
		}
		args["server"], args["command"] = server, strings.TrimSpace(command)
		ct.ssh = true
	}
	ct.asked = true
	ct.flag = outsideFrom(r.Context()) // what this command reads marks its result (not the history's mark)
	out, _ := ct.exec(r.Context(), cmd.Tool, args)
	return searchClip(out, 6000)
}

// handleChatCommand POST /api/chats/{id}/command {text}: runs a slash command and adds it and its result to the chat.
func (c *Controller) handleChatCommand(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := readJSONBody(w, r, &req); err != nil || !strings.HasPrefix(strings.TrimSpace(req.Text), "/") {
		writeJSON(w, 400, map[string]string{"error": "a command starts with /"})
		return
	}
	if !c.appendCommand(r, ch, req.Text) {
		writeJSON(w, 409, map[string]string{"error": "an answer or another command is still running: wait for it, or press Stop first"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// appendCommand runs the command and adds it and its result to the chat, with the chat marked busy meanwhile (Stop
// cancels it, other messages queue). /load may wait up to two minutes for its card, so it runs in the background.
// It returns false, doing nothing, when the chat is busy: the check and the mark are one step.
func (c *Controller) appendCommand(r *http.Request, ch *Chat, text string) bool {
	text = strings.TrimSpace(text)
	name, _ := splitCommand(text)
	word := "/" + name // not the first word of the text: "/ ssh" runs ssh too
	add := func(done bool, msgs ...ChatMsg) {
		ch.mu.Lock()
		if done { // in one step with the result, so nothing gets in between
			ch.Busy, ch.cancel, ch.Reading = "", nil, nil
		}
		ch.Messages = append(ch.Messages, msgs...)
		ch.Updated = time.Now()
		ch.saveLocked()
		ch.mu.Unlock()
		taskLive.changed("chat_" + ch.ID)
	}
	user := ChatMsg{ID: newID("m"), Role: "user", Text: text, At: time.Now()}
	ch.mu.Lock()
	if ch.Busy != "" {
		ch.mu.Unlock()
		return false
	}
	ch.stopAskLocked()
	if name != "load" {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		ch.Busy, ch.cancel = "answering", cancel
		ch.mu.Unlock()
		taskLive.changed("chat_" + ch.ID)
		res := "The command failed; see the controller log."
		outside := &outsideFlag{}
		ctx = context.WithValue(ctx, outsideKey{}, outside)
		// Deferred, so a command that ends early still leaves the chat free. What /ssh printed came from another
		// machine, and a task's text may come from the web: it stays in the history, so the mark stays with it.
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("the command /"+name, p)()
			}
			add(true, user, ChatMsg{ID: newID("m"), Role: "assistant", Text: res, Cmd: word, At: time.Now(), Outside: name == "ssh" || outside.get()})
		}()
		res = c.runCommand(r.WithContext(ctx), ch, text)
		return true
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch.Busy, ch.cancel = "answering", cancel
	ch.mu.Unlock()
	add(false, user)
	br := r.Clone(ctx) // the request ends before the card is answered
	go func() {
		defer cancel()
		res := "The command failed; see the controller log."
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("the command /load", p)()
			}
			add(true, ChatMsg{ID: newID("m"), Role: "assistant", Text: res, Cmd: word, At: time.Now()})
		}()
		res = c.runCommand(br, ch, text)
		switch {
		case ctx.Err() != nil && !strings.HasPrefix(res, "Started"):
			res = "Stopped before anything was loaded."
		case res == actionDeclined:
			res = "Not loaded: you skipped it, or nobody answered within two minutes."
		}
	}()
	return true
}
