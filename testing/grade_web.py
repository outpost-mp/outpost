#!/usr/bin/env python3
"""Marks the answers that TestWebGradeModel wrote (questions over saved web pages): is the fact right, does the answer name
the page that says it, and does it say so when no page holds the answer or the page could not be read.

    python3 testing/grade_web.py report FILE [FILE ...]     compare result files, by kind of question
    python3 testing/grade_web.py show FILE [ID ...]         the answers, with their marks

See testing/web_grade/README.md. The answers are kept as they were, so a better check here counts for old runs too.
"""
import json
import os
import re
import sys

SET = os.path.join(os.path.dirname(os.path.abspath(__file__)), "web_grade")
URL = re.compile(r"https?://[^\s<>\"'`)\]*|]+")
# The ways a model says that it did not find the answer, or could not read the page.
NOT_THERE = re.compile(
    r"\b(no|not|none|never|neither|nor|unable|cannot|without|couldn't|can't|don't|doesn't|isn't|wasn't|didn't|aren't|weren't)\b[^.!?\n]{0,140}"
    r"\b(mention|contain|specif|provid|stat|found|find|inform|list|includ|cover|say|avail|appear|detail|record|refer|answer|know|indicat|describ|exist|give|show|data|read|access|open|determin|disclos|reveal|public|report|confirm|locat|document|retriev|verif|load)"
    r"|\b(information|details?|pages?|records?|accounts|price|figure|number|cost)\b[^.!?\n]{0,80}\b(not|no|missing|lost|unknown|unavailable|undisclosed|behind)\b", re.I)


def read(name):
    with open(os.path.join(SET, name), encoding="utf-8") as f:
        return json.load(f)


def key(u):
    u = re.sub(r"^https?://(www\.)?", "", u.rstrip(".,;:!?")).split("#")[0].rstrip("/")
    return u.lower()


def mark(q, r, pages):
    a = r["answer"]
    out = {"call": "<tool_call>" in a or "<function=" in a}
    wrong = any(re.search(n, a, re.I | re.M) for n in q.get("not", []))
    if q["want"]:
        out["right"] = all(re.search(w, a, re.I) for w in q["want"]) and not wrong
    else:
        out["right"] = bool(NOT_THERE.search(a)) and not wrong
    if out["call"] or not a.strip():
        out["right"] = False
    cited = {key(u) for u in URL.findall(a)}
    out["made_up"] = sorted(c for c in cited if c not in pages)
    if q["evidence"]:
        good = {key(e["url"]) for e in q["evidence"]}
        out["cites"] = bool(cited)
        out["source"] = bool(cited & good)          # names a page that says it
        out["wrong_source"] = sorted((cited & pages) - good)
    out["full"] = out["right"] and out.get("source", True) and not out["made_up"]
    return out


def load(path):
    qs = {q["id"]: q for q in read("questions.json")}
    pages = {key(p["url"]) for p in read("site.json")}
    with open(path, encoding="utf-8") as f:
        recs = [json.loads(x) for x in f if x.strip()]
    return [{**r, **mark(qs[r["id"]], r, pages)} for r in recs if r["id"] in qs]


def share(rs, field, only=lambda r: True):
    rs = [r for r in rs if only(r)]
    return f"{sum(bool(r.get(field)) for r in rs):4d}/{len(rs):<4d}" if rs else "   -     "


def report(paths):
    sets = [(os.path.basename(p), load(p)) for p in paths]
    kinds = []
    for r in (r for _, rs in sets for r in rs):
        if r["kind"] not in kinds:
            kinds.append(r["kind"])
    print(" " * 34 + "  ".join(f"{n[:18]:18}" for n, _ in sets))

    def row(name, field, only=lambda r: True):
        print(f"{name:34}" + "  ".join(f"{share(rs, field, only):18}" for _, rs in sets))
    row("right", "right")
    for k in kinds:
        row(f"  {k}", "right", lambda r, k=k: r["kind"] == k)
    row("right and names its page", "full")
    has = lambda r: "source" in r  # noqa: E731
    row("names a page that says it", "source", has)
    row("names any page", "cites", has)
    row("names a page that does not", "wrong_source", has)
    row("made-up address", "made_up")
    row("a tool call shown as the answer", "call")
    print(f"{'seconds an answer':34}" + "  ".join(f"{sum(r['secs'] for r in rs) / max(len(rs), 1):<18.0f}" for _, rs in sets))
    print(f"{'tokens read an answer':34}" + "  ".join(f"{sum(r['prompt'] for r in rs) / max(len(rs), 1):<18.0f}" for _, rs in sets))
    rounds = sorted({r["round"] for _, rs in sets for r in rs})
    for n in rounds:
        row(f"right, round {n}", "right", lambda r, n=n: r["round"] == n)


def show(path, ids):
    for r in load(path):
        if not ids or r["id"] in ids:
            print(f"{'ok ' if r['right'] else 'NO '}{'src ' if r.get('source') else '--  '}{r['id']} (round {r['round']}, {r['secs']:.0f} s)")
            for t in r["tools"] or []:
                print("     >", t[:200])
            print("    ", " ".join(r["answer"].split())[:1500], "\n     note:", r["note"], r["error"])


if __name__ == "__main__":
    if len(sys.argv) < 3 or sys.argv[1] not in ("report", "show"):
        sys.exit(__doc__)
    if sys.argv[1] == "report":
        report(sys.argv[2:])
    else:
        show(sys.argv[2], sys.argv[3:])
