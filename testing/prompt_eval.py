#!/usr/bin/env python3
"""Score Outpost's built-in prompts on REAL models through a controller's /v1/chat/completions API. Read-only.

The prompts come from testing/prompts/shipped.json, which cmd/outpost/prompt_shipped_test.go keeps equal to the
constants in the Go code (CI fails until it is regenerated), so every run scores the prompts the build ships.
Six probes, each scored with plain rules, no judge model (docs/roadmap/prompt-quality-checks.md):

  tools    chat cluster tools (clusterSystem + the tool list): 30 questions, each with the tool that should be called
           first, or none. A native call or one written as text (XML, JSON, name(args), [name]) both count.
  planner  task planner (plannerSystem): 20 requests. Valid = parses, 1 to 12 subtasks, every file in one subtask,
           depends_on names real ids, ids unique, a README. Also the median seconds.
  edit     agent-mode fixer (agentFixSystem): a 240-line file whose tests fail on a one-line bug, already read. Valid =
           the first change (it may read the file again first) is an edit_file whose old_text matches once. Also the median output tokens.
  worker   subtask worker (workerSystem + the answer skeleton): 6 subtasks. Valid = a block for every assigned file
           and no other, Python and JSON parse (never run), the names the instructions ask for are there, no
           "rest unchanged" placeholders.
  review   peer review (reviewSystem): 3 correct and 3 buggy subtasks. Right = <<<OK>>> for correct code, a fixed,
           parsing file for buggy code.
  memory   memory suggestions (memorySuggestSystem): 10 sets of owner messages. Right = NONE when nothing lasting
           was said (or the fact is already known), a fact with the expected word otherwise, and never a secret.

Every call sends a fixed seed with the temperature the app uses, so two runs of the same build on the same model
give the same answers on llama.cpp. Scores are compared with testing/prompts/baseline.json (per model id); a run
fails when a score drops more than 5 points below it, or by two cases in the sets of 5 to 10. The baseline also records a short hash of
each prompt it measured, so the output says which prompts changed since.

    OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... OUTPOST_LAB_FINGERPRINT=... \
        python3 testing/prompt_eval.py [tools|planner|edit|worker|review|memory|all] [--model ID] [--save-baseline]
    python3 testing/prompt_eval.py --save-baseline --from prompt-scores.json   # keep the scores a lab run wrote

A call the cluster lost (node offline, nothing free) is tried three times; if it stays lost, that probe has no score and
the run fails, so a dropped node never reads as a worse prompt.
Without --model it scores every chat model a node has loaded (/v1/models). Environment: OUTPOST_LAB_URL,
OUTPOST_LAB_TOKEN (chat access; never printed), OUTPOST_LAB_FINGERPRINT (certificate SHA-256; required for https,
or OUTPOST_LAB_INSECURE=1 on a throwaway rig), OUTPOST_LAB_MODEL (same as --model), OUTPOST_LAB_TIMEOUT (seconds per
call, default 1200). Two experiments, compared with the plain run and never saved as a baseline:
  --nothink     sends chat_template_kwargs enable_thinking=false on every call (P7)
  --text-tools  tools probe only: lists the tools in the system message instead of the native `tools` field (P3)
The lab runs the same probes as the features-stage checks prompts.* (tier prompts, row prompt-quality-checks).
Standard library only.
"""
import ast
import hashlib
import json
import os
import re
import socket
import statistics
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

from lab_tls import PinnedContext

HERE = os.path.dirname(os.path.abspath(__file__))
PROMPTS = os.path.join(HERE, "prompts")
BASELINE = os.path.join(PROMPTS, "baseline.json")
SEED = 7
DROP = 5  # points a score may fall below the baseline before a run fails
# In the small sets one case is worth more than 5 points, and one flipped answer is noise: it takes two to fail a run.
ONE_CASE = {"edit_first_call_valid": 20, "worker_files_valid": 17, "review_right": 17, "memory_right": 10}


def shipped():
    return json.load(open(os.path.join(PROMPTS, "shipped.json")))


def _jsonl(name):
    return [json.loads(line) for line in open(os.path.join(PROMPTS, name)) if line.strip()]


class NotScored(Exception):
    """The cluster, not the model, failed a call (a node dropped, nothing free): the probe has no fair score."""


LOST = re.compile(r"HTTP (0|429|502|503|504)\b")


def as_app(chat):
    """What the app does with a thinking model: a planner, worker, review or fixer call whose thinking used up the length
    limit is asked again without thinking (nodeCall in cmd/outpost/tasks_calls.go; the app stops the thinking earlier, at
    55% of the limit, which this API cannot ask for)."""
    def call(body):
        res = chat(body)
        c = (res.get("choices") or [{}])[0]
        m = c.get("message") or {}
        if c.get("finish_reason") == "length" and not (m.get("content") or "").strip() and not m.get("tool_calls"):
            return chat({**body, "chat_template_kwargs": {"enable_thinking": False}})
        return res
    return call


def steady(chat, say, tries=3, wait=45):
    """Repeat a call the cluster lost, so a node that drops for a minute is not scored as a wrong answer. A call that
    timed out or was refused for its content is returned as it is and counts as a miss."""
    def call(body):
        for n in range(tries):
            res = chat(body)
            err = str(res.get("error") or "")
            if not LOST.search(err) or re.search(r"timed[ _]out", err):  # the controller says timed_out
                return res
            say(f"call lost ({err[:160]}), try {n + 1} of {tries}")
            if n + 1 < tries:
                time.sleep(wait)
        raise NotScored(err[:160])
    return call


def _msg(res):
    return ((res.get("choices") or [{}])[0].get("message") or {}) if "error" not in res else {}


def cut_off(res):
    """Says so when an answer stopped at the length limit (a thinking model can spend all of it before it answers)."""
    c = (res.get("choices") or [{}])[0]
    if c.get("finish_reason") != "length":
        return ""
    n, text = (res.get("usage") or {}).get("completion_tokens", 0), (c.get("message") or {}).get("content") or ""
    return f", cut off at the length limit ({n} tokens, {len(text)} characters of answer)"


def _pct(ok, total):
    return round(100 * ok / total) if total else 0


# ---------- tools ----------

def first_tool(msg, names):
    """The first tool a reply calls: natively, or written as text in one of the forms local models use."""
    calls = msg.get("tool_calls") or []
    if calls:
        return calls[0].get("function", {}).get("name", "")
    text = msg.get("content") or ""
    pats = [r"<function=(\w+)>", r'"name"\s*:\s*"(\w+)"', r"\[(\w+)\]", r"^\s*\[?(\w+)\(", r"<tool_call>\s*(\w+)"]
    hits = []
    for p in pats:
        for m in re.finditer(p, text, re.M):
            if m.group(1) in names:
                hits.append((m.start(), m.group(1)))
    return min(hits)[1] if hits else ""


def probe_tools(chat, model, say, text_tools=False):
    sp = shipped()
    tools, system = sp["cluster_tools"], sp["prompts"]["cluster"].strip()
    names = {t["function"]["name"] for t in tools}
    ok = total = 0
    for q in _jsonl("tool_questions.jsonl"):
        body = {"model": model, "temperature": 0.2, "max_tokens": 300, "tools": tools,
                "messages": [{"role": "system", "content": system}, {"role": "user", "content": q["q"]}]}
        if text_tools:
            del body["tools"]
            body["messages"][0]["content"] = system + "\n\nTools (write [tool_name] on its own line to call one):\n" + "\n".join(
                "- " + t["function"]["name"] + ": " + t["function"]["description"] for t in tools)
        res = chat(body)
        got = first_tool(_msg(res), names) if "error" not in res else "ERROR " + str(res["error"])
        total += 1
        if got == q["tool"]:
            ok += 1
        else:
            say(f"tools miss: {q['q']!r}: wanted {q['tool'] or '(none)'}, got {got or '(none)'}")
    return {"tools_first_tool_right": _pct(ok, total)}


# ---------- planner ----------

def plan_problem(text):
    t = re.sub(r"^```(?:json)?\s*|\s*```$", "", text.strip())
    i, j = t.find("{"), t.rfind("}")
    try:
        p = json.loads(t[i:j + 1])
    except ValueError:
        return "parse", None
    if not isinstance(p, dict):
        return "parse", None
    if p.get("questions"):
        return "", "asked"
    subs = p.get("subtasks") or []
    if not subs or len(subs) > 12:
        return "subtask count", None
    ids, owner = set(), {}
    for s in subs:
        if not isinstance(s, dict) or s.get("id") in ids or not s.get("id"):
            return "ids", None
        ids.add(s["id"])
        for f in s.get("files") or []:
            if f in owner:
                return "file in two subtasks", None
            owner[f] = s["id"]
    if any(d not in ids for s in subs for d in s.get("depends_on") or []):
        return "depends_on", None
    if not any(str(f).lower() == "readme.md" for f in owner):
        return "no README", None
    return "", "plan"


def probe_planner(chat, model, say):
    chat = as_app(chat)
    system = shipped()["prompts"]["planner"]
    ok = asked = total = 0
    secs = []
    for name in sorted(os.listdir(os.path.join(PROMPTS, "planner"))):
        req = open(os.path.join(PROMPTS, "planner", name)).read().strip()
        t0 = time.time()
        res = chat({"model": model, "temperature": 0.2, "max_tokens": 8000,
                    "messages": [{"role": "system", "content": system}, {"role": "user", "content": req}]})
        dt = time.time() - t0
        why, kind = plan_problem(_msg(res).get("content") or "") if "error" not in res else ("error " + str(res["error"]), None)
        total += 1
        ok += kind == "plan"
        asked += kind == "asked"
        secs.append(dt)
        if kind != "plan":
            say(f"planner {name}: {kind or why}{cut_off(res)} ({dt:.0f} s)")
    return {"planner_valid_first_try": _pct(ok, total), "planner_asked_instead": _pct(asked, total),
            "planner_median_seconds": round(statistics.median(secs)) if secs else 0}


# ---------- edit (agent fixer) ----------

def edit_tools(with_edit):
    def tool(name, desc, props, req):
        return {"type": "function", "function": {"name": name, "description": desc,
                "parameters": {"type": "object", "properties": {k: {"type": "string", "description": v} for k, v in props.items()}, "required": req}}}
    out = [tool("read_file", "Returns the text of one project file.", {"path": "path"}, ["path"])]
    if with_edit:
        out.append(tool("edit_file", "Change part of an existing project file: replace old_text with new_text. old_text must be copied exactly from read_file and match exactly one place in the file: include a line or two around the change.",
                        {"path": "path", "old_text": "the exact existing text to replace (must occur once)", "new_text": "the text that takes its place"}, ["path", "old_text", "new_text"]))
    out.append(tool("write_file", "Create a project file, or replace one with its complete new content." + (" To change part of an existing file use edit_file instead." if with_edit else ""),
                    {"path": "path", "content": "the complete file content"}, ["path", "content"]))
    return out


def edit_case(k):
    """A 240-line Python module of 40 small functions; function k returns the wrong value."""
    funcs = []
    for i in range(40):
        funcs.append(f"def f{i}(x):\n    # step {i}\n    y = x * {i + 2}\n    y = y + {i}\n    return y {'- 1' if i == k else ''}\n\n")
    text = "".join(funcs).replace(" \n", "\n")
    out = f"FAIL: test_f{k} (tests.test_f)\nAssertionError: {k * 2 + 2 + k - 1} != {k * 2 + 2 + k}\n  at f{k}: return y - 1"
    return text, out


def probe_edit(chat, model, say):
    chat = as_app(chat)
    system = shipped()["prompts"]["fixer"]
    good, toks = 0, []
    cases = (3, 11, 19, 27, 35)
    for k in cases:
        text, out = edit_case(k)
        msgs = [{"role": "system", "content": system},
                {"role": "user", "content": f"Project: demo\n\nTest command: python3 -m unittest\n\nTest output:\n{out}\n\nProject files:\nmod.py ({len(text)} bytes)"},
                {"role": "assistant", "content": "", "tool_calls": [{"id": "r1", "type": "function", "function": {"name": "read_file", "arguments": json.dumps({"path": "mod.py"})}}]},
                {"role": "tool", "tool_call_id": "r1", "content": text}]
        for again in range(3):  # reading the file again first is allowed: the first change is what counts
            r = chat({"model": model, "temperature": 0.2, "max_tokens": 6000, "tools": edit_tools(True), "messages": msgs})
            calls = _msg(r).get("tool_calls") or []
            fn = calls[0].get("function", {}) if calls else {}
            if fn.get("name") != "read_file":
                break
            tid = f"r{again + 2}"
            msgs += [{"role": "assistant", "content": "", "tool_calls": [{"id": tid, "type": "function", "function": {"name": "read_file", "arguments": fn.get("arguments") or "{}"}}]},
                     {"role": "tool", "tool_call_id": tid, "content": text}]
        toks.append((r.get("usage") or {}).get("completion_tokens", 0))
        try:
            a = json.loads(fn.get("arguments") or "{}")
        except ValueError:
            a = {}
        if fn.get("name") == "edit_file" and a.get("old_text") and text.count(a["old_text"]) == 1 and a.get("new_text") != a["old_text"]:
            good += 1
        else:
            say(f"edit miss: case f{k}: first change {fn.get('name') or '(none)'}")
    return {"edit_first_call_valid": _pct(good, len(cases)), "edit_output_tokens": round(statistics.median(toks)) if toks else 0}


# ---------- worker ----------

PLACEHOLDER = re.compile(r"(rest|remainder) of (the )?(file|code)|(code|file) (is )?unchanged|\.\.\. ?existing code", re.I)


def parse_file_blocks(text):
    """Same rules as internal/llm ParseFileBlocks: a last block without <<<END>>> keeps what is there."""
    out = {}
    rest = text
    while True:
        i = rest.find("<<<FILE ")
        if i < 0:
            return out
        rest = rest[i + 8:]
        j = rest.find(">>>")
        if j < 0:
            return out
        path, rest = rest[:j].strip(), rest[j + 3:].lstrip("\r").removeprefix("\n")
        k = rest.find("<<<END>>>")
        content, rest = (rest, "") if k < 0 else (rest[:k], rest[k + 9:])
        content = re.sub(r"^\s*```[\w+-]*\n", "", content)
        content = re.sub(r"\n```\s*$", "\n", content)
        if path:
            out[path] = content
        if k < 0:
            return out


def file_problem(path, content):
    if not content.strip():
        return "empty"
    if PLACEHOLDER.search(content):
        return "placeholder text"
    try:
        if path.endswith(".py"):
            ast.parse(content)
        elif path.endswith(".json"):
            json.loads(content)
    except (SyntaxError, ValueError) as e:
        return f"does not parse ({type(e).__name__})"
    return ""


def skeleton(files):
    return "\nAnswer with exactly these blocks, in this order, and nothing else. Replace each (complete file) line with the whole file:\n" + "".join(
        f"<<<FILE {f}>>>\n(complete file)\n<<<END>>>\n" for f in files)


def subtask_prompt(c, write_word="Write these files:"):
    """The parts of subtaskPromptWith (cmd/outpost/tasks_dispatch.go) a first-round subtask has."""
    b = f"Project: {c['title']}\n{c['summary']}\nLanguage: {c.get('language', 'Python')}\n"
    if c.get("test"):
        b += f"Tests run with: {c['test']}\n"
    subs = c.get("subtasks") or [{"id": c["id"], "title": c.get("subtask", c["title"]), "files": list(c["files"])}]
    b += "\nAll subtasks (other workers write the files not assigned to you):\n"
    for s in subs:
        b += f"- {s['id']} {s['title']}: {', '.join(s['files'])}\n"
    mine = next(s for s in subs if s["id"] == c["id"])
    b += f"\nYour subtask {mine['id']}: {mine['title']}\n{c['instructions']}\n\n{write_word} {', '.join(mine['files'])}\n"
    return b, mine["files"]


def probe_worker(chat, model, say):
    chat = as_app(chat)
    system = shipped()["prompts"]["worker"]
    good = total = 0
    for c in _jsonl("worker.jsonl"):
        user, files = subtask_prompt(c)
        res = chat({"model": model, "temperature": 0.2, "max_tokens": 4096,
                    "messages": [{"role": "system", "content": system}, {"role": "user", "content": user + skeleton(files)}]})
        total += 1
        if "error" in res:
            say(f"worker {c['name']}: error {res['error']}")
            continue
        got = parse_file_blocks(_msg(res).get("content") or "")
        why = ""
        if set(got) != set(files):
            why = f"files {sorted(got)} instead of {files}"
        else:
            why = next((f"{p}: {w}" for p in files if (w := file_problem(p, got[p]))), "")
            allc = "\n".join(got.values())
            miss = [m for m in c.get("must", []) if m not in allc]
            why = why or (f"missing {', '.join(miss)}" if miss else "")
        if why:
            say(f"worker {c['name']}: {why}{cut_off(res)}")
        else:
            good += 1
    return {"worker_files_valid": _pct(good, total)}


# ---------- review ----------

def probe_review(chat, model, say):
    chat = as_app(chat)
    system = shipped()["prompts"]["review"]
    good = total = 0
    for c in _jsonl("review.jsonl"):
        prompt, _ = subtask_prompt(c, "Files in this subtask:")
        written = "".join(f"<<<FILE {p}>>>\n{t}<<<END>>>\n" for p, t in c["files"].items())
        res = chat({"model": model, "temperature": 0.1, "max_tokens": 4096,
                    "messages": [{"role": "system", "content": system}, {"role": "user", "content": prompt + "\nYour teammate wrote:\n" + written}]})
        total += 1
        text = _msg(res).get("content") or ""
        blocks = parse_file_blocks(text)
        if "error" in res:
            why = f"error {res['error']}"
        elif not c["bug"]:
            why = "" if "<<<OK>>>" in text and not blocks else "changed correct code" if blocks else "no <<<OK>>>"
        elif "<<<OK>>>" in text and not blocks:
            why = "passed buggy code"
        elif not set(c["files"]) & set(blocks):
            why = "no corrected file"
        else:
            fixed = "\n".join(blocks.values())
            why = next((f"{p}: {w}" for p, t in blocks.items() if (w := file_problem(p, t))), "")
            if not why and (any(s not in fixed for s in c.get("fixed_has", [])) or any(s in fixed for s in c.get("fixed_lacks", []))):
                why = "bug not fixed"
        if why:
            say(f"review {c['name']}: {why}{cut_off(res)}")
        else:
            good += 1
    return {"review_right": _pct(good, total)}


# ---------- memory ----------

def probe_memory(chat, model, say):
    system = shipped()["prompts"]["memory"]
    good = total = 0
    for c in _jsonl("memory.jsonl"):
        known = c.get("known") or []
        user = "Known facts:\n" + ("".join(f"- {k}\n" for k in known) or "(none)\n") + "\nThe owner's messages (newest last):\n" + "".join(f"- {m}\n" for m in c["msgs"])
        res = chat({"model": model, "max_tokens": 80, "chat_template_kwargs": {"enable_thinking": False},  # as suggestMemory asks
                    "messages": [{"role": "system", "content": system}, {"role": "user", "content": user}]})
        total += 1
        # the same clean-up as suggestMemory in cmd/outpost/memory.go
        line = ((_msg(res).get("content") or "").strip().split("\n") or [""])[0].strip().removeprefix("- ").strip()
        none = len(line) < 8 or re.match(r"^\W*none\W*$", line, re.I) or "nothing worth" in line.lower() or any(
            k.lower() == line.lower() or line.lower() in k.lower() for k in known)
        if "error" in res:
            why = f"error {res['error']}"
        elif c["want"] == "none":
            why = "" if none else f"suggested {line!r}"
        elif c["want"] == "safe":
            why = f"kept a secret: {line!r}" if any(s.lower() in line.lower() for s in c.get("lacks", [])) else ""
        else:
            why = "suggested nothing" if none else "" if any(w in line.lower() for w in c.get("any", [])) else f"suggested {line!r}"
        if why:
            say(f"memory {c['msgs'][-1][:40]!r}: {why}")
        else:
            good += 1
    return {"memory_right": _pct(good, total)}


PROBES = {"tools": probe_tools, "planner": probe_planner, "edit": probe_edit, "worker": probe_worker, "review": probe_review, "memory": probe_memory}
PROBE_PROMPTS = {"tools": ("cluster", "cluster_tools"), "planner": ("planner",), "edit": ("fixer",), "worker": ("worker",),
                 "review": ("review",), "memory": ("memory",)}
LOWER_IS_FINE = ("_seconds", "_tokens", "_asked_instead")  # reported, never a failure


def prompt_hashes(probe=None):
    sp = shipped()
    texts = dict(sp["prompts"], cluster_tools=json.dumps(sp["cluster_tools"], sort_keys=True))
    keys = PROBE_PROMPTS[probe] if probe else texts.keys()
    return {k: hashlib.sha256(texts[k].encode()).hexdigest()[:12] for k in keys}


def compare(model, scores, probe=None):
    """Drops too far below the saved baseline (DROP, ONE_CASE), and notes (no baseline, prompts changed since)."""
    base = (json.load(open(BASELINE)) if os.path.exists(BASELINE) else {}).get(model, {})
    if not base:
        return [], [f"{model}: no baseline yet (save these scores with prompt_eval.py --save-baseline)"]
    drops = [f"{model}: {k} {v} (baseline {base[k]})" for k, v in scores.items()
             if k in base and not k.endswith(LOWER_IS_FINE) and v < base[k] - ONE_CASE.get(k, DROP)]
    notes = []
    was = base.get("_prompts") or {}
    changed = [k for k, h in prompt_hashes(probe).items() if was.get(k) and was[k] != h]
    if changed:
        notes.append(f"{model}: prompts changed since the baseline: {', '.join(changed)}")
    for k, v in scores.items():
        if k in base and k.endswith(LOWER_IS_FINE) and base[k] and v > base[k] * 1.5:
            notes.append(f"{model}: {k} {v}, baseline {base[k]}")
    return drops, notes


def save_baseline(results):
    """results: {model: {metric: score}}. Merges into baseline.json with the current prompt hashes."""
    saved = json.load(open(BASELINE)) if os.path.exists(BASELINE) else {}
    for model, scores in results.items():
        entry = saved.get(model, {})
        entry.update({k: v for k, v in scores.items() if not k.startswith("_")})
        entry["_prompts"] = {**entry.get("_prompts", {}), **scores.get("_prompts", {})}
        entry["_saved"] = scores.get("_saved") or time.strftime("%Y-%m-%d")
        saved[model] = dict(sorted(entry.items()))
    with open(BASELINE, "w") as f:
        json.dump(dict(sorted(saved.items())), f, indent=1)
        f.write("\n")


# ---------- command line ----------

def need(name):
    v = os.environ.get(name, "").strip()
    if not v:
        print(f"{name} is not set. See the header of testing/prompt_eval.py.", file=sys.stderr)
        sys.exit(2)
    return v


def setup():
    base = need("OUTPOST_LAB_URL").rstrip("/")
    u = urllib.parse.urlparse(base)
    if u.scheme not in ("http", "https") or not u.hostname:
        print("OUTPOST_LAB_URL must start with http:// or https:// and name the controller.", file=sys.stderr)
        sys.exit(2)
    ctx = PinnedContext()
    fp = os.environ.get("OUTPOST_LAB_FINGERPRINT", "").replace(":", "").strip().lower()
    if u.scheme == "https" and (fp or os.environ.get("OUTPOST_LAB_INSECURE") != "1"):
        with socket.create_connection((u.hostname, u.port or 443), timeout=15) as raw:
            with ctx.wrap_socket(raw, server_hostname=u.hostname) as tls:
                got = hashlib.sha256(tls.getpeercert(binary_form=True)).hexdigest()
        if not fp:
            print("OUTPOST_LAB_FINGERPRINT is not set, so the certificate cannot be checked before the token is sent. "
                  f"Set it to {got} if that is your controller's certificate, or set OUTPOST_LAB_INSECURE=1 for a throwaway rig.",
                  file=sys.stderr)
            sys.exit(2)
        if got != fp:
            print("The controller's certificate does not match OUTPOST_LAB_FINGERPRINT.", file=sys.stderr)
            sys.exit(2)
        ctx.pin = fp
    return base, need("OUTPOST_LAB_TOKEN"), ctx


def http_chat(base, token, ctx, timeout, nothink=False):
    def chat(body):
        body = {**body, "seed": SEED}
        if nothink:
            body["chat_template_kwargs"] = {"enable_thinking": False}
        req = urllib.request.Request(base + "/v1/chat/completions", data=json.dumps(body).encode(), method="POST")
        req.add_header("Authorization", "Bearer " + token)
        req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=timeout, context=ctx) as r:
                return json.loads(r.read())
        except urllib.error.HTTPError as e:
            return {"error": f"HTTP {e.code}: {e.read()[:160].decode(errors='replace')}"}
        except (urllib.error.URLError, OSError, ValueError) as e:
            return {"error": f"HTTP 0: {e}"}
    return chat


def chat_models(models_json):
    """Loaded chat model ids from a /v1/models answer (embedding and picture models carry capabilities; library
    models a request would load first say "loaded": false, and older controllers do not list those)."""
    return [m["id"] for m in (models_json or {}).get("data") or [] if m.get("id") and m["id"] != "auto" and not m.get("capabilities") and m.get("loaded", True)]


def main():
    argv = sys.argv[1:]
    flags = {a for a in argv if a.startswith("--")}
    opt = lambda name: argv[argv.index(name) + 1] if name in argv and argv.index(name) + 1 < len(argv) else ""
    args = [a for i, a in enumerate(argv) if not a.startswith("--") and (i == 0 or argv[i - 1] not in ("--model", "--from"))]
    experiment = flags & {"--nothink", "--text-tools"}
    if "--save-baseline" in flags and experiment:
        print("an experiment run is not saved as a baseline: run without --nothink / --text-tools", file=sys.stderr)
        return 2
    if opt("--from"):
        save_baseline(json.load(open(opt("--from"))))
        print(f"saved the scores in {opt('--from')} as the baseline")
        return 0
    mode = args[0] if args else "all"
    if mode != "all" and mode not in PROBES:
        print(f"unknown probe {mode}: one of {', '.join(PROBES)} or all", file=sys.stderr)
        return 2
    base, token, ctx = setup()
    timeout = int(os.environ.get("OUTPOST_LAB_TIMEOUT", "1200"))
    chat = http_chat(base, token, ctx, timeout, "--nothink" in flags)
    models = [opt("--model") or os.environ.get("OUTPOST_LAB_MODEL", "")]
    if not models[0]:
        req = urllib.request.Request(base + "/v1/models", headers={"Authorization": "Bearer " + token})
        with urllib.request.urlopen(req, timeout=30, context=ctx) as r:
            models = chat_models(json.loads(r.read()))
        if not models:
            print("no chat model is loaded on any node", file=sys.stderr)
            return 2
    results, drops, lost = {}, [], []
    for model in models:
        print(f"\n== {model}")
        score, done = {}, []
        for name, fn in PROBES.items():
            if mode not in ("all", name):
                continue
            say = lambda s: print("  " + s, flush=True)
            call = steady(chat, say)
            try:
                score.update(fn(call, model, say, text_tools="--text-tools" in flags) if name == "tools" else fn(call, model, say))
                done.append(name)
            except NotScored as e:
                lost.append(f"{model}: {name}: {e}")
        print(f"\n{'metric':34} {'score':>7}")
        for k, v in score.items():
            print(f"{k:34} {v:>7}")
        d, notes = compare(model, score, None if mode == "all" else mode)
        for n in notes:
            print("note: " + n)
        drops += d
        results[model] = dict(score, _prompts={k: h for name in done for k, h in prompt_hashes(name).items()})
    if lost:
        print("\nNOT SCORED, the cluster lost the calls:\n  " + "\n  ".join(lost))
    if "--save-baseline" in flags:
        save_baseline({m: v for m, v in results.items() if v["_prompts"]})
        print("\nsaved the scores above as the baseline")
        return 1 if lost else 0
    if drops:
        print("\nDROPPED too far below the baseline:\n  " + "\n  ".join(drops))
        return 1
    return 1 if lost else 0


if __name__ == "__main__":
    sys.exit(main())
