"""Lab stage "features": one check per roadmap row, run against a REAL controller (or the local e2e rig).

Imported by testing/lab_smoke.py when OUTPOST_LAB_STAGES contains "features". The rows and what covers them are in
testing/features/manifest.json; the checks are in testing/lab_checks/. Add a feature = add its roadmap row, add a manifest
entry (CI fails until you do) and, where it can be tested over the API, a check.

Tiers (OUTPOST_LAB_TIERS, comma-separated, default "read"):
  read     reads only (model calls that store nothing included); runs on the nightly schedule
  write    makes throwaway "lab-test-<id>" chats, projects, saved tasks, memory, a group and the one test user
           "lab-test-user" (users cannot be deleted: it is left disabled), then deletes what it made. Hand-started only.
  cluster  loads a model on one node and puts back what was there. Hand-started only; take a snapshot first.
Other variables: OUTPOST_LAB_ROWS (comma-separated roadmap rows to run, default all), OUTPOST_LAB_REPORT (write a
markdown report to this path), OUTPOST_LAB_LOAD_NODE / OUTPOST_LAB_LOAD_MODEL (cluster tier), OUTPOST_LAB_DOC_URL (row 62).
"""
import json
import os
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import lab_checks  # noqa: E402
from lab_checks import CHECKS, Ctx, Skip, PREFIX, TIERS  # noqa: E402

MANIFEST = os.path.join(HERE, "features", "manifest.json")
STAGE_ROWS = {"smoke", "inspect", "update", "pool"}


def _sweep(x):
    """Remove leftovers of a crashed earlier run (everything named lab-test-...)."""
    for path, key, base in (("/api/chats", "title", "/api/chats/"), ("/api/projects", "name", "/api/projects/"),
                            ("/api/templates", "name", "/api/templates/"), ("/api/groups", "name", "/api/groups/")):
        code, res = x.call("GET", path)
        if code != 200 or not isinstance(res, list):
            continue
        for it in res:
            if (it.get(key) or "").startswith(PREFIX) and it.get("id"):
                x.call("DELETE", base + it["id"])
                x.lab.say("info", f"swept leftover {path} item {it.get(key)}")
    code, res = x.call("GET", "/api/memory")
    for m in ((res or {}).get("memories") or []) if code == 200 else []:
        if (m.get("text") or "").startswith(PREFIX):
            x.call("DELETE", f"/api/memory/{m['id']}")


def run(lab, state):
    tiers = {t.strip() for t in os.environ.get("OUTPOST_LAB_TIERS", "read").split(",") if t.strip()} or {"read"}
    bad = tiers - set(TIERS)
    if bad:
        lab.fail(f"unknown OUTPOST_LAB_TIERS: {', '.join(sorted(bad))} (known: {', '.join(TIERS)})")
        return
    if tiers & {"write", "cluster"} and os.environ.get("GITHUB_EVENT_NAME") == "schedule":
        lab.fail("tiers write and cluster change the cluster and never run on a schedule")
        return
    only = {r.strip() for r in os.environ.get("OUTPOST_LAB_ROWS", "").split(",") if r.strip()}
    rows = json.load(open(MANIFEST))["rows"]
    lab_checks.load_all()
    x = Ctx(lab, state, time.strftime("%m%d-%H%M%S"))
    results = {}   # check id -> ("pass"|"fail"|"skip", note)
    needed = []
    for k, r in rows.items():
        if only and k not in only:
            continue
        for cid in r.get("checks", []):
            if cid not in needed:
                needed.append(cid)
    lab.say("info", f"features stage: {len(needed)} checks, tiers {', '.join(sorted(tiers))}, run {x.name}")
    try:
        if tiers & {"write", "cluster"}:
            _sweep(x)
        # user checks first: sharing needs the test user
        needed.sort(key=lambda c: (c != "admin.user-lifecycle",))
        for cid in needed:
            tier, fn = CHECKS[cid]
            if tier not in tiers:
                results[cid] = ("skip", f"tier {tier} not selected")
                continue
            t0 = time.time()
            try:
                fn(x)
                results[cid] = ("pass", "")
                lab.say("ok", f"{cid} ({time.time() - t0:.1f} s)")
            except Skip as s:
                results[cid] = ("skip", str(s))
                lab.say("info", f"{cid}: skipped, {s}")
            except Exception as e:
                results[cid] = ("fail", f"{type(e).__name__}: {e}"[:300])
                lab.fail(f"{cid}: {results[cid][1]}")
    finally:
        for msg in x.cleanup():
            lab.fail(msg)
    _report(lab, rows, results, only, tiers)


def _row_status(r, results):
    cs = [results[c][0] for c in r.get("checks", []) if c in results]
    if "fail" in cs:
        return "FAIL"
    if "pass" in cs:
        return "pass" if "skip" not in cs else "pass (some skipped)"
    if r.get("checks"):
        return "skipped"
    if r.get("stages"):
        return "other stage: " + ",".join(r["stages"])
    if r.get("e2e"):
        return "rig only"
    return "NO CHECK"


def _report(lab, rows, results, only, tiers):
    lines = ["| Row | Feature | Result | Also covered by / still manual |", "| --- | --- | --- | --- |"]
    for k, r in rows.items():
        if only and k not in only:
            continue
        extra = []
        if r.get("e2e"):
            extra.append("rig: " + ", ".join(r["e2e"]))
        if r.get("stages") and r.get("checks"):
            extra.append("stage: " + ",".join(r["stages"]))
        if r.get("manual"):
            extra.append("manual: " + r["manual"])
        lines.append(f"| {k} | {r['title']} | {_row_status(r, results)} | {'; '.join(extra)} |")
    n = {s: sum(1 for v in results.values() if v[0] == s) for s in ("pass", "fail", "skip")}
    head = f"Features stage: {n['pass']} checks passed, {n['fail']} failed, {n['skip']} skipped (tiers: {', '.join(sorted(tiers))})."
    nocheck = [k for k, r in rows.items() if not (r.get("checks") or r.get("e2e") or r.get("stages")) and (not only or k in only)]
    foot = f"Rows with no automated check at all: {', '.join(nocheck) or 'none'}."
    skipped = [f"{c} ({v[1]})" for c, v in results.items() if v[0] == "skip"]
    text = "\n".join([head, "", *lines, "", foot] + (["", "Skipped: " + "; ".join(skipped)] if skipped else []))
    print("\n" + text + "\n", flush=True)
    path = os.environ.get("OUTPOST_LAB_REPORT")
    if path:
        with open(path, "w") as f:
            f.write("# Outpost feature test\n\n" + text + "\n")
