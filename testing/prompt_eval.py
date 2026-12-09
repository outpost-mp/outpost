#!/usr/bin/env python3
"""Score local models on the prompt probes in testing/prompts/, against a REAL Outpost controller. Read-only.

Three probes, all through the controller's OpenAI-compatible API (/v1/chat/completions) on the model a node has loaded:
  tools    30 questions, each with the tool a chat should call first (or none). The tool list is
           testing/prompts/tools.json (the same descriptions as cmd/outpost/cluster_tools.go). A native tool call
           or a call written as text (XML, JSON, name(args), [name]) both count. Score: first tool right.
  edit     agent-mode fixer (PERF-1): a 240-line file whose tests fail because of a one-line bug, the file already read.
           Run twice per case, with the tools [read_file, write_file] (before) and [read_file, edit_file, write_file] (after).
           Score: edit_first_call_valid = % of cases whose first change is an edit_file that matches the file exactly once,
           or (before) a write_file that keeps the other code; edit_output_tokens = median completion tokens for it.
  planner  20 requests sent with the planner prompt read from cmd/outpost/tasks_plan.go. Score per request:
           parsed, valid (at most 12 subtasks, every file in one subtask, depends_on exist, ids unique, a README),
           and the time taken. No task is created and nothing is written on a node.

    OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... OUTPOST_LAB_MODEL=qwen3-coder-30b \
        python3 testing/prompt_eval.py [tools|planner|edit|all] [--save-baseline]

Environment: OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN (a token with chat access; never printed), OUTPOST_LAB_MODEL (the
model name as /v1/models lists it), OUTPOST_LAB_FINGERPRINT (certificate SHA-256; required for https, or OUTPOST_LAB_INSECURE=1 on a throwaway rig), OUTPOST_LAB_TIMEOUT
(seconds per call, default 600). Two experiments, each compared with the plain run (never saved as a baseline):
  --nothink     sends chat_template_kwargs enable_thinking=false on every call (P7: does a thinking model do as well
                without thinking, and how much faster?)
  --text-tools  tools mode only: leaves out the native `tools` field and lists the tools in the system message
                with "write [tool_name] to call one" (P3: does the model pick as well with text blocks?) Prints a table; exit code 1 when a metric dropped more than 5 points against
testing/prompts/baseline.json (a saved run of the same model). Standard library only. Run with a model loaded.
"""
import hashlib
import json
import os
import re
import socket
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
PROMPTS = os.path.join(HERE, "prompts")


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
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE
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
    return base, need("OUTPOST_LAB_TOKEN"), need("OUTPOST_LAB_MODEL"), ctx


def chat(base, token, ctx, body, timeout):
    if "--nothink" in sys.argv:
        body = {**body, "chat_template_kwargs": {"enable_thinking": False}}
    req = urllib.request.Request(base + "/v1/chat/completions", data=json.dumps(body).encode(), method="POST")
    req.add_header("Authorization", "Bearer " + token)
    req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=ctx) as r:
            return json.loads(r.read())
    except urllib.error.HTTPError as e:
        return {"error": f"HTTP {e.code}"}
    except (urllib.error.URLError, OSError, ValueError) as e:
        return {"error": str(e)}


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


def cluster_prompt():
    """clusterSystem from cmd/outpost/cluster_tools.go, so the probe always uses the shipped wording."""
    src = open(os.path.join(HERE, "..", "cmd", "outpost", "cluster_tools.go")).read()
    m = re.search(r"const clusterSystem = (.*?)\n\ntype clusterKey", src, re.S)
    if not m:
        print("could not read clusterSystem from cmd/outpost/cluster_tools.go", file=sys.stderr)
        sys.exit(2)
    parts = re.findall(r'"((?:[^"\\]|\\.)*)"', m.group(1))
    return json.loads('"' + "".join(parts) + '"').strip()


def run_tools(base, token, model, ctx, timeout):
    tools = json.load(open(os.path.join(PROMPTS, "tools.json")))
    names = {t["function"]["name"] for t in tools}
    system = cluster_prompt()
    ok = total = 0
    rows = []
    for line in open(os.path.join(PROMPTS, "tool_questions.jsonl")):
        q = json.loads(line)
        body = {"model": model, "temperature": 0.2, "max_tokens": 300, "tools": tools,
                "messages": [{"role": "system", "content": system}, {"role": "user", "content": q["q"]}]}
        if "--text-tools" in sys.argv:
            del body["tools"]
            body["messages"][0]["content"] = system + "\n\nTools (write [tool_name] on its own line to call one):\n" + "\n".join(
                "- " + t["function"]["name"] + ": " + t["function"]["description"] for t in tools)
        res = chat(base, token, ctx, body, timeout)
        msg = (res.get("choices") or [{}])[0].get("message", {})
        got = first_tool(msg, names) if "error" not in res else "ERROR " + str(res["error"])
        total += 1
        good = got == q["tool"]
        ok += good
        rows.append((good, q["q"], q["tool"] or "(none)", got or "(none)"))
    for good, q, want, got in rows:
        if not good:
            print(f"  miss: {q!r}: wanted {want}, got {got}")
    return {"tools_first_tool_right": round(100 * ok / total)}


def planner_prompt():
    src = open(os.path.join(HERE, "..", "cmd", "outpost", "tasks_plan.go")).read()
    m = re.search(r"const plannerSystem = `(.*?)`\n", src, re.S)
    if not m:
        print("could not read plannerSystem from cmd/outpost/tasks_plan.go", file=sys.stderr)
        sys.exit(2)
    return m.group(1)


def plan_problem(text):
    t = text.strip()
    t = re.sub(r"^```(?:json)?\s*|\s*```$", "", t)
    i, j = t.find("{"), t.rfind("}")
    try:
        p = json.loads(t[i:j + 1])
    except ValueError:
        return "parse", None
    if p.get("questions"):
        return "", "asked"
    subs = p.get("subtasks") or []
    if not subs or len(subs) > 12:
        return "subtask count", None
    ids, owner = set(), {}
    for s in subs:
        if s.get("id") in ids or not s.get("id"):
            return "ids", None
        ids.add(s["id"])
        for f in s.get("files") or []:
            if f in owner:
                return "file in two subtasks", None
            owner[f] = s["id"]
    if any(d not in ids for s in subs for d in s.get("depends_on") or []):
        return "depends_on", None
    if not any(f.lower() == "readme.md" for f in owner):
        return "no README", None
    return "", "plan"


def run_planner(base, token, model, ctx, timeout):
    system = planner_prompt()
    ok = asked = total = 0
    secs = []
    for name in sorted(os.listdir(os.path.join(PROMPTS, "planner"))):
        req = open(os.path.join(PROMPTS, "planner", name)).read().strip()
        t0 = time.time()
        res = chat(base, token, ctx, {"model": model, "temperature": 0.2, "max_tokens": 8000,
                                      "messages": [{"role": "system", "content": system}, {"role": "user", "content": req}]}, timeout)
        dt = time.time() - t0
        text = ((res.get("choices") or [{}])[0].get("message", {}) or {}).get("content") or ""
        why, kind = plan_problem(text) if "error" not in res else ("error " + str(res["error"]), None)
        total += 1
        ok += kind == "plan"
        asked += kind == "asked"
        secs.append(dt)
        if kind != "plan":
            print(f"  {name}: {kind or why} ({dt:.0f} s)")
    return {"planner_valid_first_try": round(100 * ok / total), "planner_asked_instead": round(100 * asked / total),
            "planner_median_seconds": round(sorted(secs)[len(secs) // 2])}


def fixer_prompt():
    src = open(os.path.join(HERE, "..", "cmd", "outpost", "agent.go")).read()
    m = re.search(r"const agentFixSystem = `(.*?)`\n", src, re.S)
    if not m:
        print("could not read agentFixSystem from cmd/outpost/agent.go", file=sys.stderr)
        sys.exit(2)
    return m.group(1)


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
        bad = i == k
        funcs.append(f"def f{i}(x):\n    # step {i}\n    y = x * {i + 2}\n    y = y + {i}\n    return y {'- 1' if bad else ''}\n\n")
    text = "".join(funcs).replace(" \n", "\n")
    out = f"FAIL: test_f{k} (tests.test_f)\nAssertionError: {k * 2 + 2 + k - 1} != {k * 2 + 2 + k}\n  at f{k}: return y - 1"
    return text, out


def run_edit(base, token, model, ctx, timeout):
    system = fixer_prompt()
    res = {}
    for label, with_edit in (("before", False), ("after", True)):
        good, toks = 0, []
        cases = (3, 11, 19, 27, 35)
        for k in cases:
            text, out = edit_case(k)
            msgs = [{"role": "system", "content": system},
                    {"role": "user", "content": f"Project: demo\n\nTest command: python3 -m unittest\n\nTest output:\n{out}\n\nProject files:\nmod.py ({len(text)} bytes)"},
                    {"role": "assistant", "content": "", "tool_calls": [{"id": "r1", "type": "function", "function": {"name": "read_file", "arguments": json.dumps({"path": "mod.py"})}}]},
                    {"role": "tool", "tool_call_id": "r1", "content": text}]
            r = chat(base, token, ctx, {"model": model, "temperature": 0.2, "max_tokens": 6000, "tools": edit_tools(with_edit), "messages": msgs}, timeout)
            msg = (r.get("choices") or [{}])[0].get("message", {}) if "error" not in r else {}
            toks.append((r.get("usage") or {}).get("completion_tokens", 0))
            calls = msg.get("tool_calls") or []
            if not calls:
                continue
            fn = calls[0].get("function", {})
            try:
                a = json.loads(fn.get("arguments") or "{}")
            except ValueError:
                continue
            if fn.get("name") == "edit_file":
                good += bool(a.get("old_text")) and text.count(a["old_text"]) == 1 and a.get("new_text") != a["old_text"]
            elif fn.get("name") == "write_file":
                c = a.get("content") or ""
                good += len(c) > 0.9 * len(text) and f"def f{cases[0] if k != cases[0] else cases[1]}(x)" in c
        res[label] = (round(100 * good / len(cases)), sorted(toks)[len(toks) // 2])
        print(f"  edit probe, tools {label}: first change valid {res[label][0]}%, median output {res[label][1]} tokens")
    return {"edit_first_call_valid": res["after"][0], "edit_output_tokens": res["after"][1], "edit_output_tokens_before": res["before"][1]}


def main():
    args = [a for a in sys.argv[1:] if not a.startswith("--")]
    mode = args[0] if args else "all"
    base, token, model, ctx = setup()
    timeout = int(os.environ.get("OUTPOST_LAB_TIMEOUT", "600"))
    score = {}
    if mode in ("tools", "all"):
        score.update(run_tools(base, token, model, ctx, timeout))
    if mode in ("planner", "all"):
        score.update(run_planner(base, token, model, ctx, timeout))
    if mode in ("edit", "all"):
        score.update(run_edit(base, token, model, ctx, timeout))
    print(f"\n{'metric':34} {'score':>7}")
    for k, v in score.items():
        print(f"{k:34} {v:>7}")
    path = os.path.join(PROMPTS, "baseline.json")
    saved = json.load(open(path)) if os.path.exists(path) else {}
    if "--save-baseline" in sys.argv and ("--nothink" in sys.argv or "--text-tools" in sys.argv):
        print("an experiment run is not saved as a baseline: run without --nothink / --text-tools", file=sys.stderr)
        return 2
    if "--save-baseline" in sys.argv:
        saved[model] = {**saved.get(model, {}), **score}
        json.dump(saved, open(path, "w"), indent=1)
        print(f"saved as the baseline for {model}")
        return 0
    base_scores = saved.get(model, {})
    worse = [k for k, v in score.items() if k in base_scores and not k.endswith("_seconds") and "_tokens" not in k and not k.endswith("_asked_instead") and v < base_scores[k] - 5]
    if worse:
        print("DROPPED more than 5 points against the baseline:", ", ".join(worse))
        return 1
    if not base_scores:
        print("(no baseline for this model yet: run with --save-baseline)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
