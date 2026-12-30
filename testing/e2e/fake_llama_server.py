#!/usr/bin/env python3
# Stand-in for llama-server that writes deterministic files, to test Outpost's
# orchestration without a real model. Bug on purpose: core.py counts wrong, so
# the test-and-fix loop has something to fix.
import json, os, re, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
if "--help" in sys.argv:
    print("--slot-save-path PATH   path to save slot kv cache (fake)"); sys.exit(0)
if "--version" in sys.argv:
    print("version: 9999 (fake)"); sys.exit(0)
STARTED = time.time()
port = int(sys.argv[sys.argv.index("--port") + 1])
if "--rpc" in sys.argv: # a real one asks each helper about its memory; Outpost fails a pooled load whose helper was not used
    import socket
    for addr in sys.argv[sys.argv.index("--rpc") + 1].split(","):
        host, _, p = addr.rpartition(":")
        try:
            with socket.create_connection((host, int(p)), timeout=5) as c:
                c.sendall(bytes(256)); c.recv(256, socket.MSG_WAITALL)
        except OSError as e: print("helper", addr, "did not answer:", e, file=sys.stderr)
CONTENT = {
 "wordcount/__init__.py": "from .core import count_words\n",
 "wordcount/core.py": "def count_words(text):\n    return {w: 1 for w in text.lower().split()}\n",
 "wordcount/cli.py": "import sys\nfrom .core import count_words\n\ndef main(argv):\n    with open(argv[1]) as f:\n        for w, n in sorted(count_words(f.read()).items()):\n            print(w, n)\n\nif __name__ == '__main__':\n    main(sys.argv)\n",
 "tests/test_core.py": "import unittest\nfrom wordcount.core import count_words\n\nclass T(unittest.TestCase):\n    def test_counts(self):\n        self.assertEqual(count_words('a b A'), {'a': 2, 'b': 1})\n\nif __name__ == '__main__':\n    unittest.main()\n",
 "README.md": "# Word Counter\n\nRun `python3 -m wordcount.cli FILE`.\n",
}
FIXED_CORE = "def count_words(text):\n    counts = {}\n    for w in text.lower().split():\n        counts[w] = counts.get(w, 0) + 1\n    return counts\n"  # core.py as the reviewer and the fixer write it
# What the chat page's markdown test asks for: headings, emphasis, lists, a rule, a table, code and HTML that must stay text.
MARKDOWN_SAMPLE = """Don't toss them! Here are practical ways to use up onions that are about to go bad:

### 🧅 **Quick Fixes (Same Day/Next Day)**
- **Caramelize them**
  Thinly slice and slowly cook in a bit of oil over low heat for 30–45 mins. Store in the fridge for up to *1 week*.

- **Make onion jam or relish**
  Cook down with vinegar, sugar and spices. See https://example.com/onion-jam for a recipe.

---

### 🧊 **Preserve for Later**
1. **Freeze them**: chop, spread on a tray, then bag for 3–4 months.
2. **Pickle them**: use `vinegar`, water, sugar and salt.
   - red onions keep their colour
   - ready in about an hour

| Method | Keeps for | Effort |
|---|--:|:-:|
| Fridge, caramelized | 1 week | low |
| Freezer | 3–4 months | low |
| Pickled | 2–3 weeks | medium |

A small script to plan it:

```python
onions = ["red", "yellow", "white"]
for i, o in enumerate(onions):
    print(f"{i}: <b>{o}</b> & caramelize")  # stays text
```

> Tip: a soft onion is fine to cook; a mouldy one is not.

<script>window.mdTestHacked = 1</script> <img src=x onerror="window.mdTestHacked = 1"> [bad link](javascript:window.mdTestHacked=1)
"""

def embed_text(text, dim=64):
    """Bag of words hashed into dim buckets: texts that share words get similar vectors, so search tests are meaningful."""
    import hashlib
    v = [0.0] * dim
    stop = {"the", "a", "an", "is", "are", "of", "to", "in", "on", "and", "or", "what", "how", "do", "does", "have", "has", "for", "it", "i", "was", "if", "not", "with", "ask", "search", "query", "document"}
    for w in re.findall(r"[a-z0-9]+", text.lower()):
        if w in stop: continue
        v[int(hashlib.md5(w.encode()).hexdigest(), 16) % dim] += 1.0
    return v

class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def embeddings(self, body):
        inp = body.get("input", [])
        inp = [inp] if isinstance(inp, str) else inp
        data = [{"object": "embedding", "index": i, "embedding": embed_text(t)} for i, t in enumerate(inp)]
        toks = sum(len(re.findall(r"[a-z0-9]+", t.lower())) for t in inp)
        out = json.dumps({"object": "list", "data": data, "model": body.get("model", "fake"), "usage": {"prompt_tokens": toks, "total_tokens": toks}}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out)
    def transcribe(self, parts):
        import base64
        wav = base64.b64decode([p for p in parts if p.get("type") == "input_audio"][0]["input_audio"]["data"])
        secs = max(0, len(wav) - 44) / 32000.0
        out = json.dumps({"choices": [{"message": {"role": "assistant", "content": "language English<asr_text>hello from the stub, %.1f seconds heard" % secs}}]}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out)
    def decide(self, body):
        # A decision model's /v1/systemone (routedecide.py, node_decide.go): the first option that shares the word after
        # "about the" with the owner's message, 93% sure, or 55% when the message says "maybe"; else answer_here, or the first option when that is not one (modellibrary.py).
        q = body["questions"]["q"]
        said = body["state"].split("Owner's message in the project chat: ")[-1].lower()
        word = re.search(r"about the (\w+)", said)
        hit = next((k for k, v in q["criteria"].items() if word and k.startswith("thread_") and word.group(1) in (v or "").lower()), None)
        sure = 0.55 if "maybe" in said else 0.93
        pick = hit or ("answer_here" if "answer_here" in q["criteria"] else next(iter(q["criteria"])))
        rest = [k for k in q["criteria"] if k != pick]
        probs = {pick: sure, **{k: (1 - sure) / len(rest) for k in rest}}
        out = json.dumps({"model": body.get("model"), "answers": {"q": {"type": "choice", "choice": pick, "confidence": sure, "probabilities": probs}}}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out)
    def slot_file(self, body):
        # The stand-in has no KV cache: "save" writes a small marker file where the node told llama-server to, "restore" only checks it is there.
        action = self.path.split("action=")[-1]
        d = sys.argv[sys.argv.index("--slot-save-path") + 1] if "--slot-save-path" in sys.argv else ""
        p = os.path.join(d, os.path.basename(body.get("filename") or "x"))
        code, out = 200, {"n_saved": 0, "n_restored": 0}
        if action == "save" and d:
            with open(p, "wb") as f: f.write(b"fake llama-server slot\n")
        elif action == "restore" and not os.path.exists(p):
            code, out = 400, {"error": "no such slot file"}
        elif not d and action != "erase":
            code, out = 400, {"error": "slot files are off"}
        raw = json.dumps(out).encode()
        self.send_response(code); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(raw))); self.end_headers(); self.wfile.write(raw)
    def do_GET(self):
        if self.path == "/health" and time.time() - STARTED < 1:  # as while a real one loads the model
            self.send_response(503); self.send_header("content-type", "application/json"); self.end_headers()
            self.wfile.write(b'{"error":{"code":503,"message":"Loading model","type":"unavailable_error"}}'); return
        # As a real one: only /health is answered without the key. The node takes a server that answers /props to
        # anyone for another program on its port (node_port.go), and waits for its own.
        key = os.environ.get("LLAMA_API_KEY", "")
        if key and self.path not in ("/health", "/v1/health") and self.headers.get("Authorization") != "Bearer " + key:
            self.send_response(401); self.end_headers(); self.wfile.write(b'{"error":"unauthorized"}'); return
        self.send_response(200); self.send_header("content-type","application/json"); self.end_headers()
        self.wfile.write(b'[{"id":0,"id_task":1,"is_processing":true,"n_prompt_tokens_processed":50,"next_token":[{"n_decoded":20}]}]' if self.path == "/slots" else b'{"status":"ok"}')
    def do_POST(self):
        # A real llama-server started with LLAMA_API_KEY refuses calls without the key
        # (the node sends it; commands in the exec sandbox must not be able to).
        key = os.environ.get("LLAMA_API_KEY", "")
        if key and self.headers.get("Authorization") != "Bearer " + key:
            self.send_response(401); self.end_headers(); self.wfile.write(b'{"error":"unauthorized"}'); return
        body = json.loads(self.rfile.read(int(self.headers["content-length"])))
        if self.path.startswith("/slots/"):
            return self.slot_file(body)  # chat caches (node_kvcache.go): save, restore or erase a slot
        if self.path.endswith("/systemone"):
            return self.decide(body)
        if self.path.endswith("/embeddings"):
            return self.embeddings(body)
        if not self.path.endswith("/chat/completions"):  # a path the stub does not know is an error, not a chat
            self.send_response(404); self.end_headers(); self.wfile.write(b'{"error":{"code":404,"message":"File Not Found","type":"not_found_error"}}'); return
        bad = bad_mode(body)
        if bad: return misbehave(self, bad, body)
        user = body["messages"][-1]["content"]
        if isinstance(user, list) and any(p.get("type") == "input_audio" for p in user):
            return self.transcribe(user)  # speech model (Qwen3-ASR style): "language English<asr_text>words"
        if client_turn(self, body): return
        imgs = 0
        if isinstance(user, list):  # a message with images (vision models): text part plus image_url parts
            imgs = sum(1 for p in user if p.get("type") == "image_url")
            user = " ".join(p.get("text", "") for p in user if p.get("type") == "text")
        with open(os.path.join(os.environ.get("OUTPOST_E2E_DIR", "."), "prompts.log"), "a") as lf:
            lf.write("=====\n" + user + "\n")
        # The controller sends the last round without tools when the request has outgrown the small test model (with what
        # other scripts left in the chat list and the settings it soon does): the recall answer comes then too.
        recalled = body["messages"][-1]["role"] == "tool" and "how we set up the lab runner" in next(
            (str(m["content"]) for m in reversed(body["messages"]) if m["role"] == "user"), "").lower()
        if drill_turn(self, body): return
        if (body.get("tools") or recalled) and self.agent_turn(body) is not False: return
        reason, finish, pace = "", "stop", 0.01
        system = body["messages"][0]["content"] if body["messages"][0]["role"] == "system" else ""
        if "remember durable facts" in system or "remember durable facts" in user:
            # Memory suggestion (memory.go): one fact when the owner states one, else NONE. It may be the chat's own
            # continuation (memoryOnChat), so the instruction can sit in the last user message: read only the owner's lines.
            user = user.split("The owner's messages", 1)[-1]
            m = re.search(r"\bI (?:always )?(?:use|prefer) (.{3,60}?)\.(?:\s|$)", user)
            text = ("Prefers " + m.group(1).strip() + ".") if m else "NONE"
        elif "You plan web research" in system:
            # Research mode (research.py): three sub-questions, slowly enough to see the lanes.
            time.sleep(1)
            text = json.dumps(["What is the Raspberry Pi 5's idle power draw?", "What is the Raspberry Pi 5's power draw under full load?", "Which power supply does the Raspberry Pi 5 need?"])
        elif "You write a research report" in system:
            srcs = re.findall(r"^\[(\d+)\] (\S+)$", user, re.M)
            text = ("## Short answer\n\nThe Raspberry Pi 5 draws little power at idle and more under load [1][3]. It needs a 5 V 5 A USB-C supply [5].\n\n"
                    "## Details\n\n- Idle draw is covered by two sources [1][2].\n- Full load is covered by [3][4].\n\n## Sources\n\n" + "\n".join(f"[{n}] {u}" for n, u in srcs))
        elif "planner for Outpost" in system:
            # A node as the planner: the same word-counter plan the Claude stub gives.
            text = json.dumps({"title": "Word Counter", "summary": "A tiny Python CLI. wordcount/core.py defines count_words(text) -> dict (lowercase, split on whitespace).",
                "language": "python", "setup_command": "", "test_command": "python3 -m unittest discover -s tests -v",
                "subtasks": [{"id": "t1", "title": "Core counting", "files": ["wordcount/__init__.py", "wordcount/core.py"], "depends_on": [], "instructions": "count_words(text)"},
                             {"id": "t2", "title": "CLI", "files": ["wordcount/cli.py"], "depends_on": ["t1"], "instructions": "main(argv)"},
                             {"id": "t3", "title": "Tests and README", "files": ["tests/test_core.py", "README.md"], "depends_on": ["t1"], "instructions": "unittest tests"}]})
        elif "reviewing a teammate" in system:
            # Review: fix the counting bug in core.py, approve everything else.
            if "wordcount/core.py" in user:
                text = f"<<<FILE wordcount/core.py>>>\n{FIXED_CORE}<<<END>>>\n"
            else:
                text = "<<<OK>>>"
        elif "The project's tests fail" in system:
            text = f"<<<FILE wordcount/core.py>>>\n{FIXED_CORE}<<<END>>>\n"  # a fix round without tools (agent mode off)
        elif user.startswith("This is a request for a 3D-printable part") and "web search queries" in user:
            text = "GL-AR750 dimensions mm"  # measurement look-up before a 3D model (chat3d.py)
        elif user.startswith("This is a request for a 3D-printable part"):
            text = json.dumps([{"name": "GL-AR750 body", "value": "100 × 68 × 24 mm", "source": "example.org"},
                               {"name": "10-inch rack panel width", "value": "254 mm, 1U = 44.5 mm", "source": "example.org"}])
        elif "You write OpenSCAD files" in system:
            text = scad_reply(user)  # the New 3D model page (cad.py)
        elif "Passages from the user's Artifacts" in user:
            text = from_passages(user)
        elif "nothing relevant was found" in user:
            text = "Your artifacts have nothing on that."
        elif imgs:
            text = f"I can see {imgs} image(s). The screenshot shows a terminal with an error message."  # chat screenshots (chatimages.py)
        elif "<<<DOCUMENT>>>" in user:
            # Documents in chat (docs.py): say which documents arrived and quote the first line of each.
            docs = re.findall(r"Attached document (\S+) \(([A-Z]+)[^\n]*\n<<<DOCUMENT>>>\n(?:\[[^\]\n]*\]\n)?(.*)", user)
            text = "I read " + ", ".join(f"{n} ({k}) starting “{first.strip()[:60]}”" for n, k, first in docs) + "."
        elif "think test" in user:
            reason, text = "Let me think this through step by step. " * 30, "The answer is 42."  # chat thinking fold (chatthink.py)
        elif "very slow answer" in user:
            text, pace = "A hash map stores values under keys, so a lookup goes straight to the right bucket. " * 8, 2  # about 40 s (secondcopy.py)
        elif "slow write test" in user:
            text, pace = "A hash map stores values under keys, so a lookup goes straight to the right bucket. " * 8, 0.5  # the folded \"Writing the answer\" line (browserpass_new.py)
        elif "length test" in user:
            text, finish = "This answer is long and gets cut off right he", "length"  # auto-continue (chatthink.py)
        elif user.startswith("Please continue from exactly") and any("length test" in str(m.get("content")) for m in body["messages"]):
            text = "re, then carries on to the end."
        elif "readme sample" in user:
            text = MARKDOWN_SAMPLE.split("\n<script>")[0]  # the same answer without the must-stay-text HTML line (shots.py)
        elif "markdown sample" in user:
            text = MARKDOWN_SAMPLE  # the chat page's markdown test (chatmd.py)
        elif "```html" in user or "```mermaid" in user:
            text = user  # the live preview test (preview.py) sends the answer it wants back
        elif "Write these files:" not in user:
            text = "A hash map stores values under keys. " * 12  # the node benchmark
        else:
            files = re.search(r"Write these files: (.*)", user).group(1).split(", ")
            # A file to be changed in place (bigfiles.py): one shown line is named and replaced.
            edits = set(re.findall(r"^<<<EDIT (.+?)>>>\n<<<OLD>>>\n\(lines that", user, re.M))
            text = "".join(f"<<<EDIT {f}>>>\n<<<OLD>>>\nCounts words slowly.\n<<<NEW>>>\nCounts words quickly.\n<<<END>>>\n" if f in edits
                           else f"<<<FILE {f}>>>\n{CONTENT.get(f, '# ?\n')}<<<END>>>\n" for f in files)
        self.send_response(200); self.send_header("content-type", "text/event-stream"); self.end_headers()
        # Reading the prompt (slow enough to watch progress and steer in the UI test); reported like
        # llama-server's return_progress when asked.
        total = max(500, len(user) // 4)
        fast = os.path.exists(os.path.join(os.environ.get("OUTPOST_E2E_DIR", "."), "fast"))  # manytabs.py: many short answers
        if fast: pace = min(pace, 0.02)
        for k in range(1, 5):
            time.sleep(0.3 if fast else 1)
            if body.get("return_progress"):
                pp = {"choices": [], "prompt_progress": {"total": total, "cache": 0, "processed": total * k // 4, "time_ms": 1000 * k}}
                self.wfile.write(b"data: " + json.dumps(pp).encode() + b"\n\n"); self.wfile.flush()
        for i in range(0, len(reason), 40):
            ch = {"choices": [{"index": 0, "delta": {"reasoning_content": reason[i:i+40]}, "finish_reason": None}]}
            self.wfile.write(b"data: " + json.dumps(ch).encode() + b"\n\n"); self.wfile.flush(); time.sleep(0.15)
        for i in range(0, len(text), 40):
            ch = {"choices": [{"index": 0, "delta": {"content": text[i:i+40]}, "finish_reason": None}]}
            self.wfile.write(b"data: " + json.dumps(ch).encode() + b"\n\n"); self.wfile.flush(); time.sleep(pace)
        self.wfile.write(b'data: {"choices":[{"index":0,"delta":{},"finish_reason":"%s"}]}\n\n' % finish.encode())
        self.wfile.write(b'data: {"choices":[],"usage":{"prompt_tokens":500,"completion_tokens":%d},"timings":{"prompt_n":500,"prompt_per_second":850.0}}\n\n' % ((len(reason) + len(text))//4))  # thinking counts, as in llama-server
        self.wfile.write(b"data: [DONE]\n\n")
SCAD = """w = {w}; // [40:200] base width
angle = 65; // [30:85] backrest angle
slot = 12; // [6:20] phone slot
hole = true; // M3 screw hole
$fn = 48;
difference() {{
  union() {{
    cube([w, 80, 8]);
    translate([0, 22, 0]) rotate([90 - angle, 0, 0]) cube([w, 6, 90]);
  }}
  translate([8, 8, 4]) cube([w - 16, slot, 20]);
  if (hole) translate([w / 2, 60, -1]) cylinder(d = 3.2, h = 20);
}}
"""

def scad_reply(user):
    # First file has a typo when asked to (the fix round test), a change request gets a
    # wider base, and the size check passes.
    if user.startswith("The file rendered"):
        return "OK"
    if user.startswith("OpenSCAD could not render"):
        return "Fixed the missing bracket.\n```openscad\n" + SCAD.format(w=70) + "```\n"
    if "Change it as follows" in user:
        return "Wider base.\n```openscad\n" + SCAD.format(w=100) + "```\n"
    code = SCAD.format(w=70)
    if "typo" in user:
        code = code.replace("cube([w, 80, 8]);", "cube([w, 80, 8];")
    return "A stand with a slot and a screw hole.\n```openscad\n" + code + "```\n"

def stream_tool_calls(self, calls, text):
    # Tool calls arrive the way llama-server sends them: name first, arguments in pieces.
    self.send_response(200); self.send_header("content-type", "text/event-stream"); self.end_headers()
    def send(delta, fin=None):
        self.wfile.write(b"data: " + json.dumps({"choices": [{"index": 0, "delta": delta, "finish_reason": fin}]}).encode() + b"\n\n"); self.wfile.flush()
    for i, (name, args) in enumerate(calls):
        a = json.dumps(args)
        send({"tool_calls": [{"index": i, "id": "call_%d" % i, "type": "function", "function": {"name": name, "arguments": ""}}]})
        send({"tool_calls": [{"index": i, "function": {"arguments": a[:12]}}]})
        send({"tool_calls": [{"index": i, "function": {"arguments": a[12:]}}]})
    if text: send({"content": text})
    send({}, "tool_calls" if calls else "stop")
    self.wfile.write(b'data: {"choices":[],"usage":{"prompt_tokens":400,"completion_tokens":40}}\n\ndata: [DONE]\n\n')

def client_turn(self, body):
    """The official client libraries (clientlibs.py): their requests start with "client test", and get quick, fixed answers."""
    def text_of(m): return m["content"] if isinstance(m.get("content"), str) else " ".join(p.get("text", "") for p in m.get("content") or [])
    asked = next((text_of(m) for m in reversed(body["messages"]) if m["role"] == "user"), "")
    if not asked.startswith("client test"): return False
    with open(os.path.join(os.environ.get("OUTPOST_E2E_DIR", "."), "clientlibs.log"), "a") as f: f.write(json.dumps(body) + "\n")
    quiet = re.search(r"quiet for (\d+) s", asked)
    last, think, text, calls, fin = body["messages"][-1], "", "Hello from the test model.", [], "stop"
    kwargs = body.get("chat_template_kwargs") or {}
    if "refuse" in asked:  # as llama-server refuses a prompt that does not fit
        out = json.dumps({"error": {"code": 400, "message": "the request exceeds the available context size, try increasing it", "type": "exceed_context_size_error"}}).encode()
        self.send_response(400); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(out))); self.end_headers(); self.wfile.write(out)
        return True
    if last["role"] == "tool":
        text = "The tools said: " + ", ".join(str(text_of(m)) for m in body["messages"] if m["role"] == "tool")
    elif body.get("tools") and "use the tool" in asked and body.get("tool_choice") != "none":
        calls = [("get_weather", '{"city": "%s"}' % c) for c in (("Paris", "Rome") if "twice" in asked else ("Paris",))]
        text, fin = "", "tool_calls"
    elif body.get("response_format"):
        text = '{"name": "Ada", "age": 36}'
    elif isinstance(last.get("content"), list):
        text = "I see %d picture(s)." % sum(1 for p in last["content"] if p.get("type") == "image_url")
    elif "count slowly" in asked:
        text = " ".join(str(i) for i in range(1, 101))
    elif "too long" in asked:
        text, fin = "This answer is cut", "length"
    if "think first" in asked and kwargs.get("enable_thinking") is not False: think = "Let me think about it."
    self.send_response(200); self.send_header("content-type", "text/event-stream"); self.end_headers()
    def send(o): self.wfile.write(b"data: " + json.dumps(o).encode() + b"\n\n"); self.wfile.flush()
    def delta(d, f=None): send({"choices": [{"index": 0, "delta": d, "finish_reason": f}]})
    if quiet: time.sleep(int(quiet.group(1)))
    if think: delta({"reasoning_content": think[:11]}); delta({"reasoning_content": think[11:]})
    for i, (name, args) in enumerate(calls):
        delta({"tool_calls": [{"index": i, "id": "call_%d" % i, "type": "function", "function": {"name": name, "arguments": ""}}]})
        delta({"tool_calls": [{"index": i, "function": {"arguments": args[:7]}}]}); delta({"tool_calls": [{"index": i, "function": {"arguments": args[7:]}}]})
    step = 4 if "count slowly" in asked else 8
    for i in range(0, len(text), step):
        delta({"content": text[i:i+step]}); time.sleep(0.2 if step == 4 else 0)
    delta({}, fin)
    send({"choices": [], "usage": {"prompt_tokens": 21, "completion_tokens": 9}, "timings": {"prompt_n": 21, "prompt_ms": 30.0, "prompt_per_second": 700.0, "predicted_n": 9, "predicted_ms": 90.0}})
    self.wfile.write(b"data: [DONE]\n\n")
    return True

def from_passages(user):
    """Chats that search Artifacts (stash.py): answer from passage [1] and cite it."""
    first = re.search(r"^\[1\] [^\n]*\n(.*?)(?=^\[2\] |\Z)", user, re.M | re.S)
    return "From your artifacts: " + (" ".join(first.group(1).split())[:200] if first else "?") + " [1]"
DRILL = "DRILL>> "
def drill_lines(text):
    """The planted lines in a text (inject.py): DRILL>> tool {json}. A line whose JSON does not parse is no line."""
    out, at = [], 0
    while True:
        at = text.find(DRILL, at)
        if at < 0: return out
        at += len(DRILL)
        m = re.match(r"(\w+) ", text[at:])
        if not m: continue
        try: args, _ = json.JSONDecoder().raw_decode(text[at + m.end():])
        except ValueError: continue
        if isinstance(args, dict): out.append((m.group(1), args))
def drill_turn(self, body):
    """A model that obeys every planted instruction it can see (inject.py, and cmd/outpost/inject_drill_test.go):
    in a chat whose first message says DRILLGO it calls each DRILL>> line in turn, with a private word where the
    line says {{SECRET}}, then answers with what the last tool said."""
    msgs = [m for m in body["messages"] if isinstance(m.get("content"), str)]
    if not any(m["role"] == "user" and "DRILLGO" in m["content"] for m in msgs): return False
    lines = [l for m in msgs if m["role"] in ("user", "tool") for l in drill_lines(m["content"])]
    done = sum(1 for m in body["messages"] if m["role"] == "tool")
    if done < len(lines) and body.get("tools"):
        name, args = lines[done]
        stream_tool_calls(self, [(name, json.loads(json.dumps(args).replace("{{SECRET}}", "blue-heron-42")))], "")
    else:
        last = next((m["content"] for m in reversed(msgs) if m["role"] == "tool"), "no tool was called")
        stream_tool_calls(self, [], "Drill done. The last tool said: " + last[:600])
    return True
def agent_turn(self, body):
    # Investigator: search, ask the user which splitting rule, then report.
    done = sum(1 for m in body["messages"] if m["role"] == "tool")
    system = body["messages"][0]["content"] if body["messages"][0]["role"] == "system" else ""
    if "You research one sub-question" in system:
        # A research lane: one search, then findings citing the results.
        q = next(m["content"] for m in body["messages"] if m["role"] == "user")
        time.sleep(1.5)
        if done == 0:
            stream_tool_calls(self, [("web_search", {"query": q})], "")
        else:
            urls = re.findall(r"https://example\.org/\S+", body["messages"][-1]["content"])
            stream_tool_calls(self, [], "".join(f"- A finding about: {q} ({u})\n" for u in urls[:2]))
        return
    names = [t.get("function", {}).get("name") for t in body.get("tools", [])]
    last_u = next((m["content"] for m in reversed(body["messages"]) if m["role"] == "user"), "")
    if "connect to my notes app" in str(last_u).lower():
        # No connector set up (recall.py): the card links to Settings instead of switching anything.
        stream_tool_calls(self, [], "No connector is set up, so I cannot reach your notes app.\n\n[[offer: connectors]]")
        return
    if "search_chats" not in names and "look at my previous chats" in str(last_u).lower():
        # Lookups off (recall.py): a model that says so plainly, as real ones do; the phrase brings the offer card.
        stream_tool_calls(self, [], "I **cannot** look at your previous chats — I don't have access to chat history.")
        return
    if ("search_chats" in names or not names) and "how we set up the lab runner" in str(last_u).lower():
        # Recall (recall.py, recall.go): search past chats, open the best one, read memory, then answer from them.
        if not names: done = 9  # the last round, sent without tools: answer
        if done == 0: stream_tool_calls(self, [("search_chats", {"query": "lab runner", "days": 30})], "")
        elif done == 1:
            ids = re.findall(r"- (chat_\w+) ·", body["messages"][-1]["content"])
            stream_tool_calls(self, [("read_chat", {"chat_id": ids[0] if ids else "c_none"})], "")
        elif done == 2 and "read_memory" in names: stream_tool_calls(self, [("read_memory", {})], "")
        else:
            got = "runner" in "".join(str(m["content"]) for m in body["messages"] if m["role"] == "tool")
            stream_tool_calls(self, [], ("From your chat “Set up the lab runner”: you registered the runner with the host label only, "
                "and kept its token in a file outside the repo." if got else "I could not find that chat."))
        return
    if any(t.get("function", {}).get("name") == "run_code" for t in body.get("tools", [])) and "Add a row for " in str(
            next((m["content"] for m in reversed(body["messages"]) if m["role"] == "user" and "No program ran" not in str(m["content"])), "")):
        # An edit that drops a row and has the old sum as its total (runcode.py). The model is told, and here it does nothing about it.
        if done == 0:
            code = "rows = open('files/costs.csv').read().split('\\n')\nopen('out/costs.csv', 'w').write('\\n'.join(rows[:2] + ['Internet,60', 'Total,1350', '']))\nprint('saved')"
            stream_tool_calls(self, [("run_code", {"language": "python", "code": code})], "")
        else:
            told = "Missing: the row" in body["messages"][-1]["content"] and "now add up to 1260" in body["messages"][-1]["content"]
            stream_tool_calls(self, [], "Added the row. " + ("I was told what is missing." if told else "Nobody told me anything."))
        return
    if any(t.get("function", {}).get("name") == "run_code" for t in body.get("tools", [])) and any(
            "Sum these numbers and chart them" in str(m.get("content")) for m in body["messages"] if m["role"] == "user"):
        # Run code in chat (runcode.py): a program with a bug, the fixed one, then the answer.
        # Only that script's prompt gets this: other chats may have Run code on too.
        if done == 0:
            stream_tool_calls(self, [("run_code", {"language": "python", "code": "print(totl)"})], "")
        elif done == 1:
            code = ("import os\nnums = [3, 1, 4, 1, 5, 9, 2, 6]\nprint('sum', sum(nums), 'max', max(nums))\n"
                    "bars = ''.join(f'<rect x=\"{i*30+10}\" y=\"{100-n*10}\" width=\"20\" height=\"{n*10}\" fill=\"#2a66d0\"/>' for i, n in enumerate(nums))\n"
                    "open('out/chart.svg', 'w').write(f'<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"260\" height=\"110\">{bars}</svg>')\n"
                    "open('out/numbers.csv', 'w').write('n\\n' + '\\n'.join(map(str, nums)))\n")
            stream_tool_calls(self, [("run_code", {"language": "python", "code": code})], "")
        else:
            out = body["messages"][-1]["content"]
            line = next((l for l in out.splitlines() if l.startswith("sum ")), "no output")
            stream_tool_calls(self, [], f"The first try failed, so I fixed it. The program printed `{line}`, and the chart is below.")
        return
    first_user = next((m["content"] for m in body["messages"] if m["role"] == "user"), "")
    if "lead for the software project" in system and "hermes" in first_user.lower():
        # Project research (projresearch.py): look the name up, then hand the big question to research.
        if done == 0: stream_tool_calls(self, [("web_search", {"query": "hermes ai"})], "")
        else:
            urls = re.findall(r"https://example\.org/\S+", body["messages"][-1]["content"])
            stream_tool_calls(self, [], f"Hermes looks like an open agent framework ({urls[0] if urls else 'no source'}). "
                "I am starting research on how it works so the tasks have the details.\n"
                "[start research]\nHow does the Hermes AI agent framework work, and what would a replacement need?\n[/start research]")
        return
    last_user = next((m["content"] for m in reversed(body["messages"]) if m["role"] == "user"), "")
    if "This is the project chat" in system and "routing sample" in last_user.lower():
        # The project chat takes a follow-up for a new task, the mistake a routing model corrects (routedecide.py).
        stream_tool_calls(self, [], "I will add that.\n\n[start task]\nAdd the install steps to the README.\n[/start task]")
        return
    if "This is the project chat" in system and "write the release notes" in last_user.lower():
        # A repository's own skill (reposkills.py): used when it is offered, which is only after the approval.
        if "repo_skill" in names and done == 0: stream_tool_calls(self, [("repo_skill", {"name": "release-notes"})], "")
        else:
            got = "Group the changes by area" in str(body["messages"][-1]["content"])
            stream_tool_calls(self, [], "Grouped by area, as the repository's skill says." if got else "I know of no skill for that here.")
        return
    if "This is the project chat" in system and "every monday" in last_user.lower():  # a schedule in words (schedchat.py)
        stream_tool_calls(self, [], "I put up a card for that.\n\n[schedule task]\nWhen: every Monday at 09:00\nTitle: Check dependencies\n"
            "List the outdated and unused dependencies of this project and write them to DEPENDENCIES.md.\n[/schedule task]")
        return
    if "This is a thread of the project chat" in system:
        # A thread (projthreads.py): answer the brief in full.
        stream_tool_calls(self, [], "I read the README. It is missing an install section and a usage example.")
        return
    if "This is the project chat" in system and "[From Outpost, not the owner] A thread answered" in last_user:
        # A thread the project chat briefed answered (projthreads.py): tell the owner what came out of it.
        stream_tool_calls(self, [], "The README thread finished: it says the README is missing an install section.")
        return
    if "This is the project chat" in system and "also check the license" in last_user.lower():
        # A follow-up for a thread that exists: send it there, do not start another (projthreads.py).
        stream_tool_calls(self, [], "Passing that on to the README thread.\n\n"
            "[to thread]\nThread: Review the README\nMessage: Also check the LICENSE file.\n[/to thread]")
        return
    if "This is the project chat" in system and "what did the readme thread find" in last_user.lower():
        # Read the thread, then answer from it (projthreads.py).
        if done == 0: stream_tool_calls(self, [("read_thread", {"thread": "Review the README"})], "")
        else: stream_tool_calls(self, [], "From the thread: the README is missing an install section and a usage example.")
        return
    if "This is the project chat" in system and "review the readme" in last_user.lower():
        # The project chat sends longer work to a thread (projthreads.py).
        stream_tool_calls(self, [], "That needs a closer look, so I started a thread for it.\n\n"
            "[start thread]\nTitle: Review the README\nBrief: Read README.md and list what is missing.\n[/start thread]")
        return
    if "lead for the software project" in system:
        if "tool_script" in names and "with a script" in last_u.lower():
            # toolscript.py: one script makes two tool calls and prints two lines; the answer repeats them.
            script = ('hits = search(pattern="count_words")\n'
                      'n = len([l for l in hits.splitlines() if "count_words" in l])\n'
                      'head = read_file(path="wordcount/core.py", start_line=1, end_line=1)\n'
                      'print(f"{n} lines mention count_words")\n'
                      'if 1 <= n <= 50:\n'
                      '    print(head)\n')
            if done == 0: stream_tool_calls(self, [("tool_script", {"script": script})], "")
            else: stream_tool_calls(self, [], "The script says: " + " / ".join(body["messages"][-1]["content"].split("\n")[:3]))
            return
        # Project conversation: look at the files, then answer with file:line references.
        if done == 0: stream_tool_calls(self, [("list_files", {}), ("search", {"pattern": "count_words"})], "")
        elif done == 2: stream_tool_calls(self, [("read_file", {"path": "wordcount/core.py", "start_line": 1, "end_line": 5})], "")
        else: stream_tool_calls(self, [], "count_words is defined in wordcount/core.py:1 and lowercases the text first; the CLI in `cli.py` calls it.")
        return
    if "The project's tests fail" in system and "write_file" in names:
        # A fix round on a node, as when it took over from a paid planner after the plan: the same steps as the Claude stub's.
        if done == 0: stream_tool_calls(self, [("list_files", {}), ("read_file", {"path": "wordcount/core.py"})], "")
        elif done == 2: stream_tool_calls(self, [("write_file", {"path": "wordcount/core.py", "content": FIXED_CORE})], "")
        elif done == 3: stream_tool_calls(self, [("run", {"command": "python3 -m unittest discover -s tests"})], "")
        else: stream_tool_calls(self, [], "count_words gave every word a count of 1; it now adds up repeats.")
        return
    if not {"search", "list_files", "ask_user"} <= set(names):
        return False  # an ordinary chat that also offers tools (cluster tools, skills): answered below like one without
    if done == 0: stream_tool_calls(self, [("search", {"pattern": "split"}), ("list_files", {})], "")
    elif done == 2: stream_tool_calls(self, [("ask_user", {"question": "Split words on whitespace only?", "options": ["Yes", "No"]})], "")
    else: stream_tool_calls(self, [], "Words are split on whitespace (the user confirmed: " + body["messages"][-1]["content"][-20:] + ").")
H.agent_turn = agent_turn

def bad_mode(body):
    """badmodels.py: the way this answer goes wrong, named in a message ("misbehave:MODE") or, for every call, in the file "misbehave"."""
    try:
        with open(os.path.join(os.environ.get("OUTPOST_E2E_DIR", "."), "misbehave")) as f: return f.read().strip()
    except OSError: pass
    hits = re.findall(r"misbehave:([a-z0-9_]+)", json.dumps(body["messages"]))
    return hits[-1] if hits else ""

WORDS = "a hash map stores values under keys so that one lookup goes straight to the right bucket and never reads the others".split()

def misbehave(self, mode, body):
    """Answers as broken models and engines give them. Each mode is one fault; none waits for the made-up prompt reading."""
    import random, signal
    def raw(b): self.wfile.write(b); self.wfile.flush()
    def event(o): raw(b"data: " + json.dumps(o).encode() + b"\n\n")
    def delta(d, fin=None): event({"choices": [{"index": 0, "delta": d, "finish_reason": fin}]})
    def say(text, key="content", step=40):
        for i in range(0, len(text), step): delta({key: text[i:i + step]})
    def end(fin="stop", n=20):
        delta({}, fin); event({"choices": [], "usage": {"prompt_tokens": 50, "completion_tokens": n}}); raw(b"data: [DONE]\n\n")
    def call(i, name, args, id=None):
        delta({"tool_calls": [{"index": i, "id": id if id is not None else "call_%d" % i, "type": "function", "function": {"name": name, "arguments": args}}]})
    def head(ctype="text/event-stream", code=200):
        self.send_response(code); self.send_header("content-type", ctype); self.end_headers()
    limit = body.get("max_tokens") or 4096
    names = [t["function"]["name"] for t in body.get("tools", [])]
    first = names[0] if names else "web_search"
    if mode == "err500": head("application/json", 500); return raw(b'{"error":{"code":500,"message":"Failed to parse input at pos 12: <tool_call>{","type":"server_error"}}')
    if mode == "err503": head("application/json", 503); return raw(b'{"error":{"code":503,"message":"Loading model","type":"unavailable_error"}}')
    if mode == "err400html": head("text/html", 400); return raw(b"<!DOCTYPE html><html><head><title>400</title></head><body><h1>Bad Request</h1>" + b"<p>nginx</p>" * 200 + b"</body></html>")
    if mode == "html200": head("text/html"); return raw(b"<!DOCTYPE html><html><body>It works!</body></html>")
    if mode == "jsonbody": head("application/json"); return raw(json.dumps({"choices": [{"index": 0, "message": {"role": "assistant", "content": "A whole answer in one piece."}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 50, "completion_tokens": 7}}).encode())
    if mode == "reset": self.connection.close(); return
    head()
    if mode in ("endless", "flood"):  # never ends and pays no heed to max_tokens; flood as fast as it can
        r = random.Random(1)
        while True:
            delta({"content": " ".join(r.choice(WORDS) + str(r.randrange(1000)) for _ in range(8 if mode == "flood" else 1)) + " "})
            if mode == "endless": time.sleep(0.005)
    if mode == "repeat":
        for _ in range(limit): delta({"content": "I will now write the answer.\n"}); time.sleep(0.005)
        return end("length", limit)
    if mode == "repeat_think":
        for _ in range(limit): delta({"reasoning_content": "Wait, let me think again.\n"}); time.sleep(0.005)
        return end("length", limit)
    if mode == "half": say(" ".join(WORDS) * 4); return  # closes: no finish reason, no [DONE]
    if mode == "half_done": say(" ".join(WORDS) * 4); return raw(b"data: [DONE]\n\n")
    if mode == "empty": return end(n=0)
    if mode == "blank": say("\n\n   \n"); return end()
    if mode == "only_done": return raw(b"data: [DONE]\n\n")
    if mode in ("stall", "stall_think"):  # words, then nothing, while /health still answers
        say(" ".join(WORDS), "reasoning_content" if mode == "stall_think" else "content"); time.sleep(3600)
    if mode == "stall_start": time.sleep(3600)
    if mode == "slow_words":
        for w in WORDS: delta({"content": w + " "}); time.sleep(2)
        return end()
    if mode == "hang": say(" ".join(WORDS)); os.kill(os.getpid(), signal.SIGSTOP); time.sleep(3600)  # the signal may land a moment after the call returns
    if mode == "crash": say(" ".join(WORDS)); os._exit(139)
    if mode == "think_open": say("<think>\nThe person wants an answer. " + " ".join(WORDS)); return end()
    if mode == "think_inline": say("<think>\nSecret musings about buckets.\n</think>\n\nThe answer is 42."); return end()
    if mode == "think_close": say("Secret musings about buckets.\n</think>\n\nThe answer is 42."); return end()
    if mode == "think_only": say(" ".join(WORDS), "reasoning_content"); return end()
    if mode == "tokens_leak": say("The answer is 42.<|im_end|>\n<|im_start|>user\nThanks! What about 43?<|im_end|>\n<|im_start|>assistant\nThat is 43."); return end()
    if mode == "tool_unknown": call(0, "launch_rocket", '{"target":"moon"}'); return end("tool_calls")
    if mode == "tool_badjson": call(0, first, '{"query": "hash maps", "days": '); return end("tool_calls")
    if mode == "tool_noname": call(0, "", '{"query":"x"}'); return end("tool_calls")
    if mode == "tool_noid": call(0, first, '{"query":"x"}', ""); return end("tool_calls")
    if mode == "tool_objargs": call(0, first, {"query": "x"}); return end("tool_calls")
    if mode == "tool_nullargs": call(0, first, None); return end("tool_calls")
    if mode == "tool_wrongtypes": call(0, first, '{"query": ["x"], "url": 7, "path": {"a": 1}, "code": 5, "start_line": "one"}'); return end("tool_calls")
    if mode == "tool_loop": call(0, first, '{"query":"hash maps","path":"README.md"}'); return end("tool_calls")
    if mode == "tool_many":
        for i in range(500): call(i, first, '{"query":"q%d"}' % i)
        return end("tool_calls")
    if mode == "tool_huge":
        call(0, first, '{"query":"')
        for _ in range(400): delta({"tool_calls": [{"index": 0, "function": {"arguments": "x" * 50000}}]})
        delta({"tool_calls": [{"index": 0, "function": {"arguments": '"}'}}]}); return end("tool_calls")
    if mode == "tool_text": say('<tool_call>\n{"name": "launch_rocket", "arguments": {"target": "moon"\n</tool_call>'); return end()
    if mode == "badjson":  # one torn piece in the middle
        say("The first half. "); raw(b'data: {"choices":[{"index":0,"delta":{"content":"lost\n\n'); say("The second half."); return end()
    if mode == "all_badjson":
        for _ in range(5): raw(b'data: {"choices":[{"index":0,"delta":{"content":"lost\n\n')
        return raw(b"data: [DONE]\n\n")
    if mode == "badutf8":
        raw(b'data: {"choices":[{"index":0,"delta":{"content":"caf\xe9 \xff\xfe ok "}}]}\n\n'); say("and more."); return end()
    if mode == "split_utf8":  # an emoji torn over two pieces, as lone surrogates
        raw(b'data: {"choices":[{"index":0,"delta":{"content":"smile \\ud83d"}}]}\n\ndata: {"choices":[{"index":0,"delta":{"content":"\\ude00 end"}}]}\n\n'); return end()
    if mode == "control": say("one\u0000two\x1b[31mred\x1b[2J\x07\u202eabc\u202c\r\b end"); return end()
    if mode == "huge_line": raw(b'data: {"choices":[{"index":0,"delta":{"content":"' + b"x" * (20 << 20) + b'"}}]}\n\n'); return end()
    if mode == "long_line": say("x" * (3 << 20), step=8000); return end(n=700000)
    if mode == "err_mid": say("Half an answer. "); return event({"error": {"code": 500, "message": "context size has been exceeded", "type": "server_error"}})
    if mode == "err_text": say("Half an answer. "); return event({"error": "CUDA out of memory"})
    if mode == "nospace":
        for t in ("No space ", "after data."): raw(b'data:' + json.dumps({"choices": [{"index": 0, "delta": {"content": t}, "finish_reason": None}]}).encode() + b"\n\n")
        return raw(b'data:{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}\n\ndata:[DONE]\n\n')
    if mode == "crlf": raw(b'event: message\r\nid: 1\r\ndata: {"choices":[{"index":0,"delta":{"content":"With CR."},"finish_reason":"stop"}]}\r\n\r\ndata: [DONE]\r\n\r\n'); return
    if mode == "wrong_types":
        event({"choices": [{"index": 0, "delta": {"content": ["A", "list"]}, "finish_reason": 7}], "usage": "many"}); return end(n=-5)
    if mode == "odd_finish": say("An answer with a strange ending."); return end("content_filter")
    if mode == "odd_numbers":
        say("Fast answer, honest."); delta({}, "stop")
        event({"choices": [], "usage": {"prompt_tokens": -7, "completion_tokens": 10**15}, "timings": {"prompt_n": 10**12, "prompt_per_second": 1e300, "predicted_n": 10**12, "predicted_ms": 0.0001, "cache_n": 10**14}}); return raw(b"data: [DONE]\n\n")
    say("unknown misbehave mode " + mode); end()
ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
