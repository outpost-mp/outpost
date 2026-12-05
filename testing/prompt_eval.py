#!/usr/bin/env python3
"""Score local models on the prompt probes in testing/prompts/, against a REAL Outpost controller. Read-only.

Two probes, both through the controller's OpenAI-compatible API (/v1/chat/completions) on the model a node has loaded:
  tools    30 questions, each with the tool a chat should call first (or none). The tool list is
           testing/prompts/tools.json (the same descriptions as cmd/outpost/cluster_tools.go). A native tool call
           or a call written as text (XML, JSON, name(args), [name]) both count. Score: first tool right.
  planner  20 requests sent with the planner prompt read from cmd/outpost/tasks_plan.go. Score per request:
           parsed, valid (at most 12 subtasks, every file in one subtask, depends_on exist, ids unique, a README),
           and the time taken. No task is created and nothing is written on a node.

    OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... OUTPOST_LAB_MODEL=qwen3-coder-30b \
        python3 testing/prompt_eval.py [tools|planner|all] [--save-baseline]

Environment: OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN (a token with chat access; never printed), OUTPOST_LAB_MODEL (the
model name as /v1/models lists it), optional OUTPOST_LAB_FINGERPRINT (certificate SHA-256), OUTPOST_LAB_TIMEOUT
(seconds per call, default 600). Prints a table; exit code 1 when a metric dropped more than 5 points against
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
    if u.scheme == "https" and fp:
        with socket.create_connection((u.hostname, u.port or 443), timeout=15) as raw:
            with ctx.wrap_socket(raw, server_hostname=u.hostname) as tls:
                if hashlib.sha256(tls.getpeercert(binary_form=True)).hexdigest() != fp:
                    print("The controller's certificate does not match OUTPOST_LAB_FINGERPRINT.", file=sys.stderr)
                    sys.exit(2)
    return base, need("OUTPOST_LAB_TOKEN"), need("OUTPOST_LAB_MODEL"), ctx


def chat(base, token, ctx, body, timeout):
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


def run_tools(base, token, model, ctx, timeout):
    tools = json.load(open(os.path.join(PROMPTS, "tools.json")))
    names = {t["function"]["name"] for t in tools}
    system = ("You can look at the cluster and act on it with tools. Call a tool only when the person asks about the nodes, "
              "models or their tasks, or asks you to load, unload or start something; answer everything else directly. "
              "Anything that changes the cluster asks the person first. Use only model and node names the tools returned.")
    ok = total = 0
    rows = []
    for line in open(os.path.join(PROMPTS, "tool_questions.jsonl")):
        q = json.loads(line)
        res = chat(base, token, ctx, {"model": model, "temperature": 0.2, "max_tokens": 300, "tools": tools,
                                      "messages": [{"role": "system", "content": system}, {"role": "user", "content": q["q"]}]}, timeout)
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
    print(f"\n{'metric':34} {'score':>7}")
    for k, v in score.items():
        print(f"{k:34} {v:>7}")
    path = os.path.join(PROMPTS, "baseline.json")
    saved = json.load(open(path)) if os.path.exists(path) else {}
    if "--save-baseline" in sys.argv:
        saved[model] = {**saved.get(model, {}), **score}
        json.dump(saved, open(path, "w"), indent=1)
        print(f"saved as the baseline for {model}")
        return 0
    base_scores = saved.get(model, {})
    worse = [k for k, v in score.items() if k in base_scores and not k.endswith("_seconds") and not k.endswith("_asked_instead") and v < base_scores[k] - 5]
    if worse:
        print("DROPPED more than 5 points against the baseline:", ", ".join(worse))
        return 1
    if not base_scores:
        print("(no baseline for this model yet: run with --save-baseline)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
