#!/usr/bin/env python3
"""Doc drift check (Fable review job J-5), read-only, no cluster needed: run `python3 testing/doc_drift.py` in CI or by hand.

 (a) every route written as `METHOD /path` in docs/*.md exists in the controller's route table
 (b) every file named in the code map of CLAUDE.md (the `name.go` / `web/x.js` words) exists
Intentional gaps go in testing/doc_drift_allow.txt (one line each: "route METHOD /path" or "file name"); keep it short.
Exit code 1 and the list of names when something is missing.
"""
import glob
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def norm(path):
    path = re.sub(r"\{[^}/]*\}", "{}", path)
    path = re.sub(r"<[^>/]*>", "{}", path)
    return path.rstrip("/") or "/"


def matches(route, path):
    """A route's {} segment stands for any one segment of the documented path."""
    a, b = route.split("/"), path.split("/")
    return len(a) == len(b) and all(x == y or x == "{}" or y == "{}" for x, y in zip(a, b))


def mux_routes():
    out = set()
    for f in glob.glob(os.path.join(ROOT, "cmd", "outpost", "*.go")):
        if f.endswith("_test.go"):
            continue
        for m in re.finditer(r'Handle(?:Func)?\("((?:GET|POST|PUT|DELETE|PATCH|OPTIONS)\s+)?(/[^"]*)"', open(f).read()):
            out.add(((m.group(1) or "").strip(), norm(m.group(2))))
    return out


def allow():
    p = os.path.join(ROOT, "testing", "doc_drift_allow.txt")
    return {l.strip() for l in open(p)} if os.path.exists(p) else set()


def main():
    allowed, bad = allow(), []
    routes = mux_routes()
    for f in sorted(glob.glob(os.path.join(ROOT, "docs", "*.md"))):
        for m in re.finditer(r"`(GET|POST|PUT|DELETE|PATCH) (/[A-Za-z0-9_/{}<>.\-]+)", open(f).read()):
            meth, path = m.group(1), norm(m.group(2))
            if any(rm in ("", meth) and matches(rp, path) for rm, rp in routes) or f"route {meth} {m.group(2)}" in allowed:
                continue
            bad.append(f"{os.path.basename(f)}: route {meth} {m.group(2)} is not registered")
    code = open(os.path.join(ROOT, "CLAUDE.md")).read()
    start = code.index("## Code map")
    block = code[start:code.index("## Things that bit before", start)]
    names = set(re.findall(r"`((?:web/|internal/|transfer/|bundled/)?[A-Za-z0-9_./*-]+\.(?:go|js|html|css|sh|py))`", block))
    for n in sorted(names):
        if "*" in n or f"file {n}" in allowed:
            continue
        cands = [os.path.join(ROOT, n), os.path.join(ROOT, "cmd", "outpost", n)]
        cands += glob.glob(os.path.join(ROOT, "internal", "*", n)) + glob.glob(os.path.join(ROOT, "internal", "*", "*", n))
        cands += glob.glob(os.path.join(ROOT, "transfer", n)) + glob.glob(os.path.join(ROOT, "web", n))
        if not any(os.path.exists(c) for c in cands):
            bad.append(f"CLAUDE.md code map: file {n} does not exist")
    for b in bad:
        print("DRIFT " + b)
    print(f"doc drift: {len(bad)} problem(s)")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
