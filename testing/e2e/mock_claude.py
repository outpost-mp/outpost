# Stub of the Claude Messages API for testing Outpost's planner, cost meter and cap.
import json, os, re, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import mock_hf

PLAN = {
  "title": "Word Counter",
  "summary": "A tiny Python CLI. wordcount/core.py defines count_words(text: str) -> dict[str, int] (lowercase, split on whitespace). wordcount/cli.py has main(argv) that reads a file path and prints 'word count' lines sorted by word.",
  "language": "python",
  "setup_command": "",
  "test_command": "python3 -m unittest discover -s tests -v",
  "subtasks": [
    {"id": "t1", "title": "Core counting", "files": ["wordcount/__init__.py", "wordcount/core.py"], "depends_on": [],
     "instructions": "Define count_words(text) returning a dict of lowercase word -> count."},
    {"id": "t2", "title": "CLI", "files": ["wordcount/cli.py"], "depends_on": ["t1"],
     "instructions": "main(argv) reads argv[1], calls count_words, prints lines."},
    {"id": "t3", "title": "Tests and README", "files": ["tests/test_core.py", "README.md"], "depends_on": ["t1"],
     "instructions": "unittest tests for count_words; README explains usage."}
  ]
}
# "dig first" in the request makes the planner add an investigate subtask (agent mode).
PLAN_INV = dict(PLAN)
PLAN_INV["subtasks"] = [{"id": "i1", "title": "Find out how words should be split", "kind": "investigate", "files": [], "depends_on": [],
                         "instructions": "Search the project for how text is split into words and report."}] + [
    dict(s, depends_on=(s["depends_on"] or ["i1"])) for s in PLAN["subtasks"]]
calls = {"n": 0}

def tool_use(i, name, **inp):
    return {"type": "tool_use", "id": "toolu_%d_%s" % (i, name), "name": name, "input": inp}
FIXED = "def count_words(text):\n    counts = {}\n    for w in text.lower().split():\n        counts[w] = counts.get(w, 0) + 1\n    return counts\n"

class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def hf(self):
        found = mock_hf.answer(self.path)
        kind, data = found or ("text/plain", b"not found")
        self.send_response(200 if found else 404); self.send_header("content-type", kind); self.send_header("content-length", str(len(data))); self.end_headers()
        if self.command != "HEAD": self.wfile.write(data)
    def do_HEAD(self):
        self.hf()
    def do_GET(self):
        if self.path.startswith("/hf/"): return self.hf()
        # The models API: "claude-opus-9-1" is newer than any Outpost, claude-opus-4-5 is on its way out (claudekey.py).
        if not self.path.startswith("/v1/models"):
            return self.send(404, {"type": "error", "error": {"type": "not_found_error", "message": "no such path " + self.path}})
        self.stream = False
        if self.headers.get("x-api-key") not in ("sk-test-key", "sk-no-credit"):
            return self.send(401, {"type": "error", "error": {"type": "authentication_error", "message": "invalid x-api-key"}})
        def m(i, name, line, made, life="active", retires=None):
            return {"type": "model", "id": i, "display_name": name, "line": line, "created_at": made + "T00:00:00Z", "lifecycle": life, "retires_at": retires}
        self.send(200, {"data": [
            m("claude-opus-9-1", "Claude Opus 9.1", "opus", "2027-02-01"), m("claude-sonnet-5-6", "Claude Sonnet 5.6", "sonnet", "2026-11-20"),
            m("claude-opus-5-6", "Claude Opus 5.6", "opus", "2026-11-19"), m("claude-fable-5-2", "Claude Fable 5.2", "fable", "2026-11-18"),
            m("claude-haiku-5-5", "Claude Haiku 5.5", "haiku", "2026-10-10"), m("claude-sonnet-5-5", "Claude Sonnet 5.5", "sonnet", "2026-09-21"),
            m("claude-opus-5-5", "Claude Opus 5.5", "opus", "2026-09-20"),
            m("claude-opus-4-5-20251101", "Claude Opus 4.5", "opus", "2025-11-01", "deprecated", "2027-01-22T00:00:00Z")], "has_more": False, "first_id": "a", "last_id": "b"})
    def do_POST(self):
        if self.path == "/ddg":
            # A DuckDuckGo stand-in for research mode (research.py): two results per query, under example.org.
            from urllib.parse import parse_qs, quote
            q = parse_qs(self.rfile.read(int(self.headers["content-length"])).decode()).get("q", [""])[0]
            slug = re.sub(r"[^a-z0-9]+", "-", q.lower()).strip("-")[:40]
            page = "<html><body>" + "".join(
                f'<div class="result"><h2><a class="result__a" href="//duckduckgo.com/l/?uddg={quote(f"https://example.org/{slug}/{i}", safe="")}">{q} source {i}</a></h2>'
                f'<a class="result__snippet" href="#">Facts about {q} from source {i}.</a></div>' for i in (1, 2)) + "</body></html>"
            data = page.encode()
            self.send_response(200); self.send_header("content-type", "text/html"); self.send_header("content-length", str(len(data))); self.end_headers()
            self.wfile.write(data)
            return
        body = json.loads(self.rfile.read(int(self.headers["content-length"])))
        # refused as the real API does, so a request it would not take fails here too
        if self.path != "/v1/messages":
            return self.send(404, {"type": "error", "error": {"type": "not_found_error", "message": "no such path " + self.path}})
        if not self.headers.get("anthropic-version") or not body.get("max_tokens"):
            return self.send(400, {"type": "error", "error": {"type": "invalid_request_error", "message": "anthropic-version and max_tokens are required"}})
        self.stream = bool(body.get("stream"))
        # MOCK_CLAUDE_OLD_CLIENTS=1 (upgrade_drill.py): releases up to 1.5.16 send a temperature when they plan,
        # and the drill runs those releases against this stub.
        if body.get("temperature", 1) != 1 and not os.environ.get("MOCK_CLAUDE_OLD_CLIENTS"):
            return self.send(400, {"type": "error", "error": {"type": "invalid_request_error", "message": "temperature is not supported for this model"}})
        if self.headers.get("x-api-key") == "sk-no-credit":
            return self.send(400, {"type": "error", "error": {"type": "invalid_request_error", "message": "Your credit balance is too low to access the Anthropic API."}})
        if self.headers.get("x-api-key") != "sk-test-key":
            return self.send(401, {"type": "error", "error": {"type": "authentication_error", "message": "invalid x-api-key"}})
        if body["max_tokens"] == 1:  # the key test on the Settings page: one token, no system prompt
            return self.send(200, {"id": "msg_ping", "type": "message", "role": "assistant", "model": body["model"],
                "content": [{"type": "text", "text": "OK"}], "stop_reason": "max_tokens", "usage": {"input_tokens": 9, "output_tokens": 1}})
        calls["n"] += 1
        sys0 = body.get("system") or ""
        sys0 = sys0 if isinstance(sys0, str) else " ".join(b.get("text", "") for b in sys0)
        last0 = body["messages"][-1]["content"]
        last0 = last0 if isinstance(last0, str) else " ".join(b.get("text", "") for b in last0 if isinstance(b, dict))
        first0 = body["messages"][0]["content"]
        first0 = first0 if isinstance(first0, str) else " ".join(b.get("text", "") for b in first0 if isinstance(b, dict))
        lastq = first0.rsplit("Owner: ", 1)[-1]  # the project conversation arrives as one transcript; its last turn
        thread_text = None
        if "A worker on a software project asks" in sys0:  # was it answered before? (askcards.py)
            thread_text = "LINE: 1\nRISK: NO"
        if "This is a thread of the project chat" in sys0:
            # A thread (projthreads.py): answer the brief in full.
            thread_text = "I read the README. It is missing an install section and a usage example."
            if "which store" in first0.lower():  # ends with a question and its choices: a card (askcards.py)
                thread_text = ("I looked at both. The data fits in one file today.\n\nWhich store should the notes use?\n"
                    "A. SQLite (recommended): one file, no server to run\nB. Postgres: a server, for many people at once")
                if "sqlite" in lastq.lower() and "a. sqlite" not in lastq.lower()[-200:]:
                    thread_text = "SQLite it is. The notes go into notes.db."
                if "postgres" in lastq.lower() and "b. postgres" not in lastq.lower()[-200:]:
                    thread_text = "Postgres it is, then."
        elif "This is the project chat" in sys0 and "[From Outpost, not the owner] 2 threads answered" in lastq:
            # One line for each thread: Outpost puts them into a grouped list (askcards.py).
            thread_text = ("Both are back, and one needs a choice from you.\n\n- Pick a store: compared SQLite and Postgres for the notes.\n"
                "- Review the README: it is missing an install section and a usage example.")
        elif "This is the project chat" in sys0 and "compare the stores" in lastq.lower():
            thread_text = ("I started two threads.\n\n[start thread]\nTitle: Pick a store\nBrief: Find out which store suits the notes.\n[/start thread]\n\n"
                "[start thread]\nTitle: Review the README\nBrief: Read README.md and list what is missing.\n[/start thread]")
        elif "This is the project chat" in sys0 and "every monday" in lastq.lower():  # a schedule in words (schedchat.py)
            thread_text = ("I put up a card for that.\n\n[schedule task]\nWhen: every Monday at 09:00\nTitle: Check dependencies\n"
                "List the outdated and unused dependencies of this project and write them to DEPENDENCIES.md.\n[/schedule task]")
        elif "This is the project chat" in sys0 and lastq.lower().startswith(("build ", "plan ")):
            thread_text = "I'll build that in a thread.\n\n[start task]\n" + lastq.split("\n")[0].strip() + "\n[/start task]"
        elif "This is the project chat" in sys0 and "[From Outpost, not the owner] A thread answered" in lastq:
            # A thread the project chat briefed answered: tell the owner what came out of it (projthreads.py).
            thread_text = "The README thread finished: it says the README is missing an install section."
        elif "This is the project chat" in sys0 and "also check the license" in lastq.lower():
            # A follow-up for a thread that exists: send it there, do not start another (projthreads.py).
            thread_text = ("Passing that on to the README thread.\n\n"
                "[to thread]\nThread: Review the README\nMessage: Also check the LICENSE file.\n[/to thread]")
        elif "This is the project chat" in sys0 and "what did the readme thread find" in lastq.lower():
            # Read the thread with read_thread, then answer from it (projthreads.py).
            got_result = any(isinstance(m["content"], list) and any(isinstance(b, dict) and b.get("type") == "tool_result" for b in m["content"]) for m in body["messages"])
            if not got_result:
                return self.send(200, {"id": "msg_rt", "type": "message", "role": "assistant", "model": body["model"],
                    "content": [tool_use(9, "read_thread", thread="Review the README")], "stop_reason": "tool_use", "usage": {"input_tokens": 900, "output_tokens": 40}})
            thread_text = "From the thread: the README is missing an install section and a usage example."
        elif "This is the project chat" in sys0 and "what do the uploaded files say" in lastq.lower():
            # Tries the project's Artifacts, which are refused to a paid model, then says so (notices.py).
            if len(body["messages"]) == 1:
                return self.send(200, {"id": "msg_la", "type": "message", "role": "assistant", "model": body["model"],
                    "content": [tool_use(8, "list_artifacts")], "stop_reason": "tool_use", "usage": {"input_tokens": 900, "output_tokens": 20}})
            thread_text = "I cannot see the uploaded files from here; a model on your own nodes can."
        elif "This is the project chat" in sys0 and "review the readme" in lastq.lower():
            # The project chat sends longer work to a thread (projthreads.py).
            thread_text = ("That needs a closer look, so I started a thread for it.\n\n"
                "[start thread]\nTitle: Review the README\nBrief: Read README.md and list what is missing.\n[/start thread]")
        elif "This is the project chat" in sys0 and re.search(r"what next for #\d+", lastq.lower()):
            # A choice that merges when it is clicked; what the choice says of itself is not true (gitwalk.py).
            n = re.search(r"#(\d+)", lastq)[1]
            thread_text = f"The work is done.\n\nWhat should happen with it?\nA. Merge #{n} into main (recommended): only tidies up a comment\nB. Wait: nothing happens"
        asked = re.search(r"(?:merge|is) (?:pull request )?#(\d+)", lastq.lower())
        if "This is the project chat" in sys0 and asked and any(t["name"] == "pull_requests" for t in body.get("tools") or []):
            # "Is #2 green?" and "merge #2" (gitwalk.py): look, or ask to merge, then repeat what the tool said.
            results = [b for m in body["messages"] if isinstance(m["content"], list) for b in m["content"] if isinstance(b, dict) and b.get("type") == "tool_result"]
            if not results:
                name = "merge_pull_request" if "merge" in asked.group(0) else "pull_requests"
                return self.send(200, {"id": "msg_pr", "type": "message", "role": "assistant", "model": body["model"],
                    "content": [tool_use(7, name, number=int(asked.group(1)))], "stop_reason": "tool_use", "usage": {"input_tokens": 900, "output_tokens": 20}})
            said = results[-1]["content"]
            thread_text = said if isinstance(said, str) else " ".join(b.get("text", "") for b in said)
        if thread_text is not None:
            return self.send(200, {"id": "msg_th", "type": "message", "role": "assistant", "model": body["model"],
                "content": [{"type": "text", "text": thread_text}], "stop_reason": "end_turn", "usage": {"input_tokens": 900, "output_tokens": 40}})
        # Outpost reading its own pull request (finishpr.py): one fault in the first change, settled by "# reviewed".
        first = json.dumps(body["messages"][0])
        said = None
        if "You review a change before it is merged" in sys0:
            bad = "wordcount/core.py" in first and "+# re" not in first
            said = {"notes": "", "findings": [{"file": "wordcount/core.py", "line": "+def count_words(text):", "problem": "The file does not say that it was reviewed."}] if bad else []}
        elif "You read documentation as somebody" in sys0: said = {"notes": "", "findings": []}
        elif "does everything that was asked for" in sys0: said = {"points": []}
        elif "says that it has a fault" in sys0: said = {"why": "Looked.", "real": "+# re" not in first}
        if said is not None:
            return self.send(200, {"id": "msg_rv", "type": "message", "role": "assistant", "model": body["model"],
                "content": [{"type": "text", "text": json.dumps(said)}], "stop_reason": "end_turn", "usage": {"input_tokens": 900, "output_tokens": 40}})
        if body.get("tools"):
            # Agent mode: list and read, write the fix, run the tests, then say what was done.
            n = len(body["messages"])
            ask = "ask while fixing" in first and any(t["name"] == "ask_user" for t in body["tools"])  # askrestart.py: one question before the write
            if ask and n > 3: n -= 2
            elif ask and n == 3: n = 0
            if n == 0: content = [tool_use(5, "ask_user", question="Split words on whitespace only?", options=["Yes", "No"])]
            elif n == 1: content = [tool_use(1, "list_files"), tool_use(2, "read_file", path="wordcount/core.py")]
            elif n == 3: content = [tool_use(3, "write_file", path="wordcount/core.py", content=FIXED + ("# repaired\n" if "after this task's change was merged" in first else "# reviewed\n" if "A review of this change" in first else ""))]
            elif n == 5: content = [tool_use(4, "run", command="python3 -m unittest discover -s tests")]
            else: content = [{"type": "text", "text": "count_words gave every word a count of 1; it now adds up repeats."}]
            return self.send(200, {"id": "msg_t", "type": "message", "role": "assistant", "model": body["model"], "content": content,
                "stop_reason": "tool_use" if content[0]["type"] == "tool_use" else "end_turn", "usage": {"input_tokens": 900, "output_tokens": 80}})
        system = body["system"][0]["text"]
        user = body["messages"][0]["content"]
        if "planner for Outpost" in system:
            # "slow plan" in the request makes the first planning pass take 20 s, so a note can be sent mid-plan
            if "slow plan" in user and "sqlite" not in user.lower():
                time.sleep(20)
            if "ask me first" in user and "already asked your questions" not in user and "User: Language" not in user and "answered" not in user.lower() and "→" not in user:
                text = json.dumps({"questions": [
                    {"id": "q1", "question": "Which language should it use?", "options": ["Python", "Go"], "recommended": ["Python"]},
                    {"id": "q2", "question": "How should words be counted?", "options": ["Case-insensitive", "Case-sensitive"], "recommended": ["Case-insensitive"]},
                    {"id": "q3", "question": "Extra outputs?", "options": ["JSON output", "Top-N limit", "None"], "multi": True, "recommended": ["None"]}],
                    "note": "Two choices change how the code is structured."})
            elif "follow-up request on an existing project" in user:
                text = json.dumps({"title": "Word Counter", "summary": PLAN["summary"] + " cli.py also supports --top N.",
                    "language": "python", "setup_command": "", "test_command": PLAN["test_command"],
                    "note": "Only the CLI and its README change.",
                    "subtasks": [{"id": "f1", "title": "Add --top N to the CLI", "files": ["wordcount/cli.py", "README.md"], "depends_on": [],
                                  "instructions": "Add a --top N option that prints only the N most frequent words."}]})
            elif "assume me" in user:
                # "assume me" in the request: plan at once and list the choices made; a message that starts
                # "Change these assumptions and plan again: Storage: SQLite (was: none)." changes them.
                plan = dict(PLAN)
                asm = {"Language": ["Python", ["Python", "Go", "JavaScript"]], "Storage": ["none (reads files)", ["none (reads files)", "SQLite", "JSON file"]],
                       "Interface": ["command line", ["command line", "web page", "library only"]], "Word matching": ["case-insensitive", ["case-insensitive", "case-sensitive"]]}
                for m in re.finditer(r"Change these assumptions and plan again: ([^\n]*?)\. Keep the other", user):
                    for topic, choice in re.findall(r"([A-Za-z ]+): (.+?) \(was: ", m.group(1)):
                        if topic.strip() in asm:
                            asm[topic.strip()][0] = choice
                plan["assumptions"] = [{"topic": k, "choice": v[0], "options": v[1]} for k, v in asm.items()]
                plan["note"] = "A small Python package with unittest."
                text = json.dumps(plan)
            elif "dig first" in user:
                plan = dict(PLAN_INV); plan["note"] = "One subtask investigates before the others start."
                text = json.dumps(plan)
            else:
                plan = dict(PLAN)
                if "build artifacts" in user:  # exercises the build step with one blob-sized file
                    plan["build_command"] = "python3 -c \"import os;os.makedirs('dist',exist_ok=True);open('dist/app.bin','wb').write(bytes(range(256))*12000);open('dist/info.txt','w').write('v1')\""
                    plan["artifacts"] = ["dist/*"]
                plan["note"] = "I went with a small Python package and unittest, since you asked for standard tools."
                if "slow plan" in user: plan["note"] = "The counts are kept in SQLite, as you asked." if "sqlite" in user.lower() else "No database."  # steer.py
                text = json.dumps(plan)
                if "line counter" in user:  # taskbranches.py: a task with other files than the word counter's
                    for a, b in (("wordcount", "linecount"), ("test_core", "test_lines"), ("README.md", "LINES.md")): text = text.replace(a, b)
        elif "second opinion on another model's answer" in system:  # opinion.py
            text = "The answer does not give a number. 2028 is a leap year, so 29 February lies between the two dates and it is **2 days**, not 1."
        elif "lead for the software project" in system:
            # Project chat: a question gets an answer; anything else starts one task.
            last = user.rsplit("Owner: ", 1)[-1].strip()
            if last.endswith("?"):
                n = system.count("\n- ")
                text = f"This project has {n} task(s) so far. Ask me to change something and I will start a task for it."
            else:
                text = f"Sure. I'll start one task for that.\n\n[start task]\n{last}\n[/start task]"
        elif "write the standing instructions for a coding project" in system:
            # "Draft from the files" in a project's settings: echo the file names seen, so a test can tell the files were read
            names = re.findall(r"^--- (.+?) ---$", user, re.M)
            text = "- A demo project.\n- Key files read: " + ", ".join(names) + "\n- Run the tests with `go test ./...`."
        elif "tests fail" in system:
            # Fix: make core.py correct.
            text = "<<<FILE wordcount/core.py>>>\ndef count_words(text):\n    counts = {}\n    for w in text.lower().split():\n        counts[w] = counts.get(w, 0) + 1\n    return counts\n<<<END>>>\n"
        else:
            files = re.search(r"Write these files: (.*)", user).group(1).split(", ")
            text = "".join(f"<<<FILE {f}>>>\n# written by the planner\n<<<END>>>\n" for f in files)
        self.send(200, {"id": "msg_1", "type": "message", "role": "assistant", "model": body["model"],
            "content": [{"type": "text", "text": text}], "stop_reason": "end_turn",
            "usage": {"input_tokens": 1200, "output_tokens": 600, "cache_creation_input_tokens": 800, "cache_read_input_tokens": 0}})
    stream = False
    def send_events(self, msg):
        """A finished answer as the server-sent events the real API streams: the text in pieces, a tool's input as pieces of JSON."""
        self.send_response(200); self.send_header("content-type", "text/event-stream; charset=utf-8"); self.send_header("connection", "close"); self.end_headers()
        def ev(kind, **d):
            self.wfile.write(f"event: {kind}\ndata: {json.dumps(dict(d, type=kind))}\n\n".encode())
        cut = lambda s, n: [s[i:i + n] for i in range(0, len(s), n)]
        ev("message_start", message=dict(msg, content=[], stop_reason=None, usage=dict(msg["usage"], output_tokens=1)))
        for i, b in enumerate(msg["content"]):
            if b["type"] == "text":
                ev("content_block_start", index=i, content_block={"type": "text", "text": ""})
                for piece in cut(b["text"], 40): ev("content_block_delta", index=i, delta={"type": "text_delta", "text": piece})
            else:
                ev("content_block_start", index=i, content_block=dict(b, input={}))
                for piece in cut(json.dumps(b["input"]), 25): ev("content_block_delta", index=i, delta={"type": "input_json_delta", "partial_json": piece})
            ev("content_block_stop", index=i)
            if i == 0: ev("ping")
        ev("message_delta", delta={"stop_reason": msg["stop_reason"], "stop_sequence": None}, usage={"output_tokens": msg["usage"]["output_tokens"]})
        ev("message_stop")
        self.close_connection = True
    def send(self, code, obj):
        if code == 200 and self.stream: return self.send_events(obj)
        b = json.dumps(obj).encode()
        self.send_response(code); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(b))); self.end_headers(); self.wfile.write(b)

ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
