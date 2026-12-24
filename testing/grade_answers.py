#!/usr/bin/env python3
"""Grades how well chats answer from documents: does the search find the right passage, is the answer right, does it name the
right source, and does it say so when the documents do not hold the answer.

    python3 testing/grade_answers.py run [--out FILE] [--only a,b] [--kinds table,absent] [--part held] [--times 3] [--label L] [--node ID]
    python3 testing/grade_answers.py ask --from asked.jsonl --server http://127.0.0.1:9110 [--out FILE] [...]
                                                                the same without Outpost: sends a llama-server what a chat would send
    python3 testing/grade_answers.py report FILE [FILE ...]     compare result files
    python3 testing/grade_answers.py show FILE ID [ID ...]      the answers given to a question

run needs OUTPOST_LAB_URL, OUTPOST_LAB_PASSWORD (the admin's; an API token may not add documents) and OUTPOST_LAB_FINGERPRINT.
It makes a folder in Artifacts from testing/kb_grade/docs, asks each question of questions.json in a chat of its own, and
deletes both. A run started again with the same --out goes on where it stopped. See testing/kb_grade/README.md.
"""
import argparse
import http.cookiejar
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import prompt_eval  # noqa: E402  (setup(): address and pinned certificate)

FOLDER = "Grade answers (test)"
SET = os.path.join(HERE, "kb_grade")
# The ways a model says that the documents do not hold the answer.
NOT_THERE = re.compile(
    r"(?:\b(?:no|not|none|never|neither|nor|unable|cannot|without)|n['’]t)\b[^.!?\n]{0,120}\b(mention|contain|specif|provid|stat|found|find|inform|list|includ|cover|say|said|avail|appear|detail|record|refer|document|passage|answer|know|indicat|describ|address|defin|exist|give|given|show|data)"
    r"|\b(mention|information|details?|passages?|documents?|record|data)\b[^.!?\n]{0,60}(?:\b(?:not|no|missing|absent)|n['’]t)\b", re.I)
CITED = re.compile(r"\[(\d+(?:\s*,\s*\d+)*)\]")


class Web:
    """A signed-in browser session, as far as the API needs one."""

    def __init__(self, base, ctx, password):
        self.base = base
        self.op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ctx), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.call("POST", "/api/login", {"password": password})

    def raw(self, method, path, data=None, ctype="application/json", timeout=120):
        req = urllib.request.Request(self.base + path, data=data, method=method)
        if method != "GET":
            req.add_header("Content-Type", ctype)
        try:
            with self.op.open(req, timeout=timeout) as r:
                return json.loads(r.read() or b"null")
        except urllib.error.HTTPError as e:
            raise SystemExit(f"{method} {path}: {e.code} {e.read()[:300].decode(errors='replace')}") from None

    def call(self, method, path, body=None, timeout=120):
        return self.raw(method, path, None if body is None else json.dumps(body).encode(), timeout=timeout)


def questions():
    with open(os.path.join(SET, "questions.json"), encoding="utf-8") as f:
        return json.load(f)


def read(path):
    if not os.path.exists(path):
        return []
    with open(path, encoding="utf-8") as f:
        return [json.loads(x) for x in f if x.strip()]


def grade(q, answer, sources):
    """sources: the names of the files the answer cites with [n]."""
    out = {}
    wrong = any(re.search(n, answer) for n in q.get("not", []))
    if q["kind"] == "absent":
        told = q["want"] and all(re.search(w, answer) for w in q["want"])  # what the documents say instead, such as whom to ask
        out["right"] = bool(told or NOT_THERE.search(answer)) and not wrong
    else:
        out["right"] = all(re.search(w, answer) for w in q["want"]) and not wrong
    if q["evidence"]:
        out["source"] = any(s in {e["file"] for e in q["evidence"]} for s in sources)
        out["gave_up"] = not out["right"] and bool(NOT_THERE.search(answer))
    return out


def found(q, hits, use=6):
    """Whether every passage that holds the answer is among the hits a chat would use."""
    texts = [(h["resource"], "\n".join(x for x in (h["resource"], h.get("h", ""), h["t"]) if x)) for h in hits[:use]]
    return all(any(f == e["file"] and re.search(e["text"], t) for f, t in texts) for e in q["evidence"])


def folder(w, fid):
    """Fills the folder and waits for its index."""
    names = sorted(os.listdir(os.path.join(SET, "docs")))
    for n in names:
        with open(os.path.join(SET, "docs", n), "rb") as f:
            w.raw("POST", f"/api/stash/{fid}/resources?name={urllib.parse.quote(n)}", f.read(), "application/octet-stream")
    end = time.time() + 1800
    while time.time() < end:
        d = w.call("GET", f"/api/stash/{fid}")
        st = (d.get("stash") or d)
        if st["status"] in ("ready", "needs_reindex"):
            if st.get("failed"):
                raise SystemExit(f"{st['failed']} documents could not be indexed: {json.dumps(d)[:600]}")
            print(f"{len(names)} documents, {st['passages']} passages, search model {st.get('model') or 'none'}", flush=True)
            return
        time.sleep(2)
    raise SystemExit("indexing took over 30 minutes")


def last_answer(w, cid, messages, timeout):
    end = time.time() + timeout
    while time.time() < end:
        c = w.call("GET", f"/api/chats/{cid}")
        ms = c.get("messages") or []
        if len(ms) >= messages and ms[-1]["role"] == "assistant":
            return ms[-1]
        time.sleep(0.7)
    return {"error": f"no answer in {timeout} s"}


def chosen(a):
    return [q for q in questions() if (not a.only or q["id"] in a.only.split(",")) and (not a.kinds or q["kind"] in a.kinds.split(",")) and a.part in ("all", "held" if q.get("held") else "tuned")]


def cited(text):
    return {int(x) for g in CITED.findall(text) for x in g.split(",")}


def keep(a, q, r):
    r = {"id": q["id"], "kind": q["kind"], "label": a.label, **r, **grade(q, r["answer"], r["cites"])}
    with open(a.out, "a", encoding="utf-8") as f:
        f.write(json.dumps(r, ensure_ascii=False) + "\n")
    print(f"{'ok ' if r['right'] else 'NO '} {r['secs']:6.1f}s {'found' if r['found'] else 'NOT FOUND' if q['evidence'] else '-':9} {q['id']:20} {' '.join(r['answer'].split())[:110]} {r['error']}", flush=True)


def run(a):
    base, _, ctx = prompt_eval.setup()
    w = Web(base, ctx, prompt_eval.need("OUTPOST_LAB_PASSWORD"))
    qs = chosen(a)
    done = {(r["id"], r["round"]) for r in read(a.out)}
    for old in w.call("GET", "/api/stash")["stashes"]:  # of a run that was killed
        if old["name"] == FOLDER:
            w.call("DELETE", f"/api/stash/{old['id']}")
    fid = w.call("POST", "/api/stash", {"name": FOLDER})["id"]
    try:
        folder(w, fid)
        for n in range(1, a.times + 1):
            for q in qs:
                if (q["id"], n) in done:
                    continue
                before = q.get("before", "")
                hits = w.call("POST", f"/api/stash/{fid}/search", {"q": (before + " " + q["q"]).strip(), "k": 8})["hits"]
                t0 = time.time()
                cid = w.call("POST", "/api/chats", {"text": before or q["q"], "stashes": [fid], "run_code": False, "node": a.node})["id"]
                try:
                    m = last_answer(w, cid, 2, a.timeout)
                    if before and not m.get("error"):
                        t0 = time.time()
                        w.call("POST", f"/api/chats/{cid}/messages", {"text": q["q"]})
                        m = last_answer(w, cid, 4, a.timeout)
                finally:
                    w.call("DELETE", f"/api/chats/{cid}")
                text = m.get("text") or ""
                nums = cited(text)
                keep(a, q, {"round": n, "model": m.get("model", ""), "secs": round(time.time() - t0, 1), "prompt": m.get("prompt", 0), "found": found(q, hits), "answer": text,
                            "cites": [s["resource"] for s in m.get("sources") or [] if s["n"] in nums], "searched": m.get("searched", ""), "error": m.get("error", ""), "note": m.get("note", ""), "think": len(m.get("think") or "")})
    finally:
        w.call("DELETE", f"/api/stash/{fid}")
    report([a.out])


def ask(a):
    """What TestStashGradeModel wrote (OUTPOST_KB_OUT), straight to a model server: a third of the time of a run, for trying a
    change to the search or to the wording. Thinking is off."""
    qs, done = {q["id"]: q for q in chosen(a)}, {(r["id"], r["round"]) for r in read(a.out)}
    for d in read(a.asked):
        q = qs.get(d["id"])
        for n in range(1, a.times + 1):  # one question's rounds in a row: the server reads the passages once
            if not q or (q["id"], n) in done:
                continue
            t0 = time.time()
            body = {"messages": d["messages"], "max_tokens": 600, "seed": n, "cache_prompt": True, "chat_template_kwargs": {"enable_thinking": False}}
            req = urllib.request.Request(a.server + "/v1/chat/completions", json.dumps(body).encode(), {"Content-Type": "application/json"})
            with urllib.request.urlopen(req, timeout=a.timeout) as resp:
                text = json.loads(resp.read())["choices"][0]["message"]["content"] or ""
            nums = cited(text)
            keep(a, q, {"round": n, "secs": round(time.time() - t0, 1), "found": d["found"], "answer": text, "cites": [f for i, f in enumerate(d["files"], 1) if i in nums], "searched": "", "error": ""})
    report([a.out])


def regrade(recs):
    """Grades the kept answers again, so that a better check counts for old runs too."""
    qs = {q["id"]: q for q in questions()}
    return [{**r, **grade(qs[r["id"]], r["answer"], r["cites"])} for r in recs if r["id"] in qs]


def report(paths):
    rows = [("answers", lambda r: True, "right"), ("  where the passage was found", lambda r: r["kind"] not in ("absent", "general") and r["found"], "right"),
            ("  where it was not", lambda r: r["kind"] not in ("absent", "general") and not r["found"], "right"), ("  not in the documents, and said so", lambda r: r["kind"] == "absent", "right"),
            ("  nothing to do with them", lambda r: r["kind"] == "general", "right"), ("passage found", lambda r: r["kind"] not in ("absent", "general"), "found"),
            ("right source cited", lambda r: r["kind"] not in ("absent", "general"), "source"), ("said it is not there, but it is", lambda r: r["kind"] not in ("absent", "general"), "gave_up")]
    sets = [regrade(read(p)) for p in paths]
    print(" " * 38 + "".join(f"{os.path.basename(p)[:20]:>22}" for p in paths))
    for name, use, key in rows:
        cells = []
        for s in sets:
            rs = [r for r in s if use(r)]
            cells.append(f"{sum(bool(r.get(key)) for r in rs)}/{len(rs)} {100 * sum(bool(r.get(key)) for r in rs) // max(len(rs), 1)}%" if rs else "-")
        print(f"{name:38}" + "".join(f"{c:>22}" for c in cells))
    print(f"{'seconds, middle one':38}" + "".join(f"{sorted(r['secs'] for r in s)[len(s) // 2] if s else 0:>22}" for s in sets))
    print("\nwrong in more than half of the rounds:")
    for p, s in zip(paths, sets):
        ids = {}
        for r in s:
            ids.setdefault(r["id"], []).append(r["right"])
        print(f"  {os.path.basename(p)}: " + " ".join(i for i, v in ids.items() if 2 * sum(v) < len(v)))


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    r, k = sub.add_parser("run"), sub.add_parser("ask")
    for c in (r, k):
        c.add_argument("--out", default="answer-grades.jsonl")
        c.add_argument("--only", default="", help="ids of questions")
        c.add_argument("--kinds", default="")
        c.add_argument("--part", default="all", choices=["all", "tuned", "held"], help="held: the questions written after the tuning")
        c.add_argument("--times", type=int, default=1)
        c.add_argument("--label", default="")
        c.add_argument("--timeout", type=int, default=900)
    r.add_argument("--node", default="auto")
    k.add_argument("--from", dest="asked", required=True)
    k.add_argument("--server", required=True)
    sub.add_parser("report").add_argument("files", nargs="+")
    s = sub.add_parser("show")
    s.add_argument("file")
    s.add_argument("ids", nargs="+")
    a = p.parse_args()
    if a.cmd == "run":
        run(a)
    elif a.cmd == "ask":
        ask(a)
    elif a.cmd == "report":
        report(a.files)
    else:
        for x in regrade(read(a.file)):
            if x["id"] in a.ids:
                print(f"== {x['id']} round {x['round']}: right {x['right']}, found {x['found']}, cites {x['cites']}\n{x['answer']}\n{x['error']}\n{x['searched']}\n")


if __name__ == "__main__":
    main()
