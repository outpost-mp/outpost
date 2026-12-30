"""Lab stage "features": one check per roadmap row, run against a REAL controller (or the local e2e rig).

Imported by testing/lab_smoke.py when OUTPOST_LAB_STAGES contains "features". The rows and what covers them are in
testing/features/manifest.json; the checks are in testing/lab_checks/. Add a feature = add docs/roadmap/<slug>.md (its front matter is the manifest entry; CI fails until it is valid) and, where it can be tested over the API, a check.

Tiers (OUTPOST_LAB_TIERS, comma-separated, default "read"):
  read     reads only (model calls that store nothing included); runs on the nightly schedule
  account  signs in as the one test user "lab-test-user" (reused every run, disabled again at the end) to check what a plain
           account may do; needs OUTPOST_LAB_PASSWORD; runs on the nightly schedule
  write    makes throwaway "lab-test-<id>" chats, projects, saved tasks, memory, a group and the one test user
           "lab-test-user" (users cannot be deleted: it is left disabled), then deletes what it made. Hand-started only.
  cluster  loads a model on one node and puts back what was there. Hand-started only; take a snapshot first.
  live     real chats, 3D models, skills, tasks and file edits on the models already loaded (testing/lab_checks/live_*.py);
           throwaway items like write; settings it changes are put back (placement goes to Loaded for the run so chats load no
           model; needs OUTPOST_LAB_PASSWORD). Hand-started only; 1 to 2 hours.
           Run only these with OUTPOST_LAB_ROWS=lab-live-feature-runs.
  prompts  scores the built-in prompts on every loaded chat model against testing/prompts/baseline.json (testing/prompt_eval.py);
           read-only, 30 to 60 minutes per model. Hand-started only: OUTPOST_LAB_TIERS=prompts OUTPOST_LAB_ROWS=prompt-quality-checks.
  tasks    grades about 30 project tasks on the loaded models with hidden checks (testing/task_grade); makes tasks in the test
           account and deletes them; several hours, in parts. Hand-started only: OUTPOST_LAB_TIERS=tasks
           OUTPOST_LAB_ROWS=project-task-grades (more variables: testing/lab_checks/tasks.py).
Other variables: OUTPOST_LAB_ROWS (comma-separated legacy row numbers or item slugs to run, default all), OUTPOST_LAB_REPORT (write a
markdown report to this path), OUTPOST_LAB_FAILED (write the ids of the failed checks to this path), OUTPOST_LAB_LOAD_NODE / OUTPOST_LAB_LOAD_MODEL (cluster tier), OUTPOST_LAB_DOC_URL (row 62).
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
STAGE_ROWS = {"smoke", "inspect", "update", "pool", "share", "chaos", "benchmark", "attack"}


def _load_items():
    """Rows from docs/roadmap/<slug>.md front matter (same format as roadmap_manifest_test.go parses), keyed by slug."""
    out = {}
    d = os.path.join(HERE, "..", "docs", "roadmap")
    for f in sorted(os.listdir(d)) if os.path.isdir(d) else []:
        if not f.endswith(".md") or f == "README.md":
            continue
        text = open(os.path.join(d, f), encoding="utf-8").read()
        if not text.startswith("---\n") or "\n---" not in text[4:]:
            continue
        fm = {}
        for line in text[4:text.index("\n---", 4)].split("\n"):
            k, sep, v = line.partition(":")
            if sep:
                fm[k.strip()] = v.strip()
        lst = lambda key: [p.strip() for p in fm.get(key, "").split(",") if p.strip()]
        r = {"title": fm.get("title", f[:-3])}
        for key in ("checks", "e2e", "stages"):
            if lst(key):
                r[key] = lst(key)
        if fm.get("manual"):
            r["manual"] = fm["manual"]
        out[f[:-3]] = r
    return out


def _sweep(x):
    """Remove leftovers of a crashed earlier run (everything named lab-test-...) and put back settings a killed live run changed."""
    from lab_checks.live_util import restore_all
    try:
        n = restore_all(x)
        if n:
            x.lab.say("info", f"put back {n} setting(s) a killed earlier live run had changed")
    except Exception as e:
        x.lab.say("warn", str(e))
    try:
        from lab_checks.live_users import sweep_user
        sweep_user(x)
    except Exception as e:
        x.lab.say("warn", f"could not check the standing test account: {e}")
    for path, key, base in (("/api/chats", "title", "/api/chats/"), ("/api/projects", "name", "/api/projects/"),
                            ("/api/templates", "name", "/api/templates/"), ("/api/groups", "name", "/api/groups/")):
        code, res = x.call("GET", path)
        if code != 200 or not isinstance(res, list):
            continue
        for it in res:
            if (it.get(key) or "").startswith(PREFIX) and it.get("id"):
                x.call("DELETE", base + it["id"])
                x.lab.say("info", f"swept leftover {path} item {it.get(key)}")
    try:
        from lab_checks.live_gitea import sweep
        sweep(x)
    except Exception as e:
        x.lab.say("warn", f"could not sweep the Gitea test repositories: {e}")
    code, res = x.call("GET", "/api/memory")
    for m in ((res or {}).get("memories") or []) if code == 200 else []:
        if (m.get("text") or "").startswith(PREFIX):
            x.call("DELETE", f"/api/memory/{m['id']}")
    # live tier: skills, 3D models and stashes it made
    code, res = x.call("GET", "/api/skills")
    for s in ((res or {}).get("skills") or []) if code == 200 else []:
        if (s.get("name") or "").startswith(PREFIX) and s.get("mine"):
            x.call("DELETE", f"/api/skills/{s['id']}")
            x.lab.say("info", f"swept leftover skill {s['name']}")
    code, res = x.call("GET", "/api/cad")
    for m in ((res or {}).get("models") or []) if code == 200 else []:
        if (m.get("title") or "").startswith(PREFIX):
            x.call("DELETE", f"/api/cad/{m['id']}")
    code, res = x.call("GET", "/api/stash")
    for s in (res if isinstance(res, list) else (res or {}).get("stashes") or []) if code == 200 else []:
        if (s.get("name") or "").startswith(PREFIX) and os.environ.get("OUTPOST_LAB_PASSWORD"):
            try:
                x.admin("DELETE", f"/api/stash/{s['id']}")
            except Exception as e:  # a stash that will not go must not stop the run
                x.lab.say("warn", f"could not sweep stash {s.get('name')}: {e}")


def run(lab, state):
    tiers = {t.strip() for t in os.environ.get("OUTPOST_LAB_TIERS", "read").split(",") if t.strip()} or {"read"}
    bad = tiers - set(TIERS)
    if bad:
        lab.fail(f"unknown OUTPOST_LAB_TIERS: {', '.join(sorted(bad))} (known: {', '.join(TIERS)})")
        return
    if tiers & {"write", "cluster", "live", "prompts", "tasks"} and os.environ.get("GITHUB_EVENT_NAME", "") not in ("", "workflow_dispatch"):
        lab.fail("tiers write, cluster, live, prompts and tasks change the cluster or hold its models for long, and never run on a schedule")
        return
    only = {r.strip() for r in os.environ.get("OUTPOST_LAB_ROWS", "").split(",") if r.strip()}
    rows = json.load(open(MANIFEST))["rows"]
    rows.update(_load_items())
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
        if tiers & {"write", "cluster", "live", "tasks"}:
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
    if os.environ.get("OUTPOST_LAB_FAILED"):  # only ids that are in this repository: testing/lab_issue.py puts them in a public issue
        with open(os.environ["OUTPOST_LAB_FAILED"], "w") as f:
            f.write(" ".join(c for c, v in results.items() if v[0] == "fail"))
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
