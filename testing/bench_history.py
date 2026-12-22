#!/usr/bin/env python3
"""The standing speed benchmark's results: testing/bench/history.jsonl, one JSON object a line, oldest first.

The lab stage "benchmark" (testing/lab_bench.py) measures and compares; this file reads, checks and shows the results.
How to run it and read the trend: docs/BENCHMARK.md. Standard library only.

    python3 testing/bench_history.py trend                     every series as a table, newest last
    python3 testing/bench_history.py add bench-results.jsonl   append a run's results (or its saved log) to the history
    python3 testing/bench_history.py add FILE --new-baseline "why"   the same, and later runs compare from here on
    python3 testing/bench_history.py check                     is the history file valid? (also run by lab_unit_test.py)
"""
import argparse
import json
import os
import re
import statistics
import sys

HISTORY = os.path.join(os.path.dirname(os.path.abspath(__file__)), "bench", "history.jsonl")
VERSION = 1       # of the line format. Change it only with a reader for the old one.
LOG_MARK = "BENCH "  # the stage prints each result behind this, so a saved log works as input too
KEEP = 5          # results at each end of a series that make a baseline

# metric -> (label, unit, higher is better, worse by this share is a regression, and by at least this much)
METRICS = {
    "load_s": ("load", "s", False, 0.30, 1.5),
    "first_chat_s": ("first chat", "s", False, 0.40, 0.5),
    "ttft_s": ("first word", "s", False, 0.20, 0.3),
    "prompt_tps": ("reads", "tok/s", True, 0.20, 0),
    "gen_tps": ("writes", "tok/s", True, 0.15, 0),
}
FIELDS = ("v", "date", "outpost", "llama", "cluster", "node", "model", "settings", "ctx", *METRICS,
          "prompt_tokens", "gen_tokens", "runs")


class BadHistory(ValueError):
    pass


def line(rec):
    """One history line: always the same fields in the same order."""
    out = {k: rec[k] for k in FIELDS}
    if rec.get("baseline"):
        out["baseline"] = rec["baseline"]
    return json.dumps(out, ensure_ascii=True)


def check(rec):
    missing = [k for k in FIELDS if k not in rec]
    extra = [k for k in rec if k not in FIELDS and k != "baseline"]
    if missing or extra:
        raise BadHistory(f"missing {missing}, unknown {extra}")
    if rec["v"] != VERSION:
        raise BadHistory(f"format {rec['v']!r}, this script reads {VERSION}")
    if not re.fullmatch(r"\d{4}-\d\d-\d\d", rec["date"]):
        raise BadHistory(f"date {rec['date']!r}")
    if not re.fullmatch(r"(cpu|gpu)-[0-9a-f]{6}", rec["node"]):
        # The file is public: a node goes in under a code, never its name.
        raise BadHistory("node must be a code such as cpu-1a2b3c, not a name")
    for k in METRICS:
        if isinstance(rec[k], bool) or not isinstance(rec[k], (int, float)) or rec[k] <= 0:
            raise BadHistory(f"{k} is {rec[k]!r}")


def parse(text, where="input"):
    """Results from a history file, a results file or a saved run log (lines with BENCH in them)."""
    marked = LOG_MARK + "{" in text
    out = []
    for n, raw in enumerate(text.splitlines(), 1):
        if marked:
            if LOG_MARK + "{" not in raw:
                continue
            raw = raw[raw.index(LOG_MARK + "{") + len(LOG_MARK):]
        if not raw.strip():
            continue
        try:
            rec = json.loads(raw)
            check(rec)
        except (ValueError, TypeError) as e:  # BadHistory is a ValueError
            raise BadHistory(f"{where} line {n}: {e}") from None
        out.append(rec)
    return out


def load(path=HISTORY):
    if not os.path.exists(path):
        return []
    with open(path, encoding="utf-8") as f:
        return parse(f.read(), os.path.basename(path))


def key(rec):
    """Results compare only within a series: same cluster, node (its code changes with its CPU or GPU), model and settings."""
    return tuple(rec[k] for k in ("cluster", "node", "model", "settings"))


def series(history, rec):
    """Earlier results comparable with rec, from the newest accepted baseline on."""
    past = [r for r in history if key(r) == key(rec)]
    for i in range(len(past) - 1, -1, -1):
        if past[i].get("baseline"):
            return past[i:]
    return past


def worse(metric, now, then):
    """The share by which now is worse than then when that is a regression, else 0."""
    _, _, higher, share, floor = METRICS[metric]
    by = (then - now) if higher else (now - then)
    return by / then if by > share * then and by >= floor else 0


def compare(history, rec):
    """[(metric, now, then, share, which)] for each regression. Checked against the newest results (a sudden drop)
    and against the first ones of the series (many small drops, none of them big enough to be noticed alone)."""
    past = series(history, rec)
    out = []
    for m in METRICS:
        for which, part in (("recent", past[-KEEP:]), ("first", past[:KEEP])):
            if not part:
                continue
            then = statistics.median(r[m] for r in part)
            share = worse(m, rec[m], then)
            if share:
                out.append((m, rec[m], then, share, which))
                break
    return out


def describe(reg):
    m, now, then, share, which = reg
    label, unit = METRICS[m][:2]
    return f"{label} {now:g} {unit}, was {then:g} {unit} in the {which} results ({share:.0%} worse)"


def trend(history):
    """Markdown: a table per series, newest last, with the change of each figure against the line before it."""
    groups = {}
    for r in history:
        groups.setdefault(key(r), []).append(r)
    if not groups:
        return "No results yet."
    out = []
    for (cluster, node, model, settings), recs in groups.items():
        out += [f"### {model} on {node} ({cluster}, settings {settings})", "",
                "| Date | Outpost | llama.cpp | " + " | ".join(f"{v[0]} ({v[1]})" for v in METRICS.values()) + " | |",
                "| --- " * (4 + len(METRICS)) + "|"]
        for i, r in enumerate(recs):
            cells = []
            for m in METRICS:
                diff = f" ({(r[m] - recs[i - 1][m]) / recs[i - 1][m]:+.0%})" if i else ""
                cells.append(f"{r[m]:g}{diff}")
            notes = ["regression: " + ", ".join(METRICS[x[0]][0] for x in compare(recs[:i], r))] if compare(recs[:i], r) else []
            if r.get("baseline"):
                notes.append("new baseline: " + r["baseline"])
            out.append(f"| {r['date']} | {r['outpost']} | {r['llama']} | " + " | ".join(cells) + f" | {'; '.join(notes)} |")
        out.append("")
    return "\n".join(out).rstrip()


def add(recs, path=HISTORY, baseline=""):
    """Append results that are not in the file yet; returns how many were new."""
    have = {line({**r, "baseline": ""}) for r in load(path)}
    new = [r for r in recs if line({**r, "baseline": ""}) not in have]
    with open(path, "a", encoding="utf-8") as f:
        for r in new:
            f.write(line({**r, "baseline": baseline} if baseline else r) + "\n")
    return len(new)


def main(argv=None):
    p = argparse.ArgumentParser(description="Results of the standing speed benchmark (docs/BENCHMARK.md)")
    p.add_argument("--history", default=HISTORY)
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("trend")
    sub.add_parser("check")
    a = sub.add_parser("add")
    a.add_argument("file")
    a.add_argument("--new-baseline", default="", metavar="WHY")
    args = p.parse_args(argv)
    try:
        if args.cmd == "add":
            with open(args.file, encoding="utf-8") as f:
                recs = parse(f.read(), args.file)
            if not recs:
                raise BadHistory(f"{args.file} has no results in it")
            print(f"{add(recs, args.history, args.new_baseline)} of {len(recs)} results added to {args.history}")
        elif args.cmd == "check":
            print(f"{len(load(args.history))} results, all valid")
        else:
            print(trend(load(args.history)))
    except (BadHistory, OSError) as e:
        print(e, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
