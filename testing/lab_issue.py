#!/usr/bin/env python3
"""Keeps one open GitHub issue per lab workflow while its runs fail, as .github/workflows/notify-failure.yml does for the
workflows on GitHub: the lab's own Gitea tells nobody about a red run.

Last step of the .gitea/workflows/*.yml jobs. A failed run opens the issue "Lab failure: <name>" or changes its text (a
soak that fails every half hour must not send a mail each time). A run that passed takes what it tested off the list,
and closes the issue when nothing is left: a smoke test by hand does not close the issue of a failed update.

The repository is public and the lab is a private network, so nothing from the log goes into the issue: only the names of
stages, tiers and checks, which are in this repository, run numbers and times. Words that do not look like one are left out.

Environment:
  OUTPOST_GITHUB_ISSUE_TOKEN  a fine-grained GitHub token for this repository only with "Issues: Read and write". Without
                              it nothing is posted and the run stays as it is
  OUTPOST_LAB_JOB             the name in the title
  OUTPOST_LAB_STATE           the job's status: success, failure, or cancelled (then nothing happens)
  OUTPOST_LAB_STAGES, OUTPOST_LAB_TIERS, OUTPOST_LAB_ROWS  what the run was asked to test
  OUTPOST_LAB_RAN             file with what it tested instead (testing/lab_soak.py); empty: nothing, so a pass says nothing
  OUTPOST_LAB_FAILED          file with the ids of failed checks (testing/lab_suite.py)
"""
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request

REPO = os.environ.get("OUTPOST_GITHUB_REPO", "outpost-mp/outpost")
API = os.environ.get("OUTPOST_GITHUB_API", "https://api.github.com").rstrip("/")
MARK = re.compile(r"<!-- lab-issue: (\{.*?\}) -->")
FOOT = "\n\n---\n_Posted by `testing/lab_issue.py` from the lab runner._"


def github(token, method, path, body=None):
    req = urllib.request.Request(API + path, data=None if body is None else json.dumps(body).encode(), method=method)
    req.add_header("User-Agent", "outpost-lab-issue")
    req.add_header("Accept", "application/vnd.github+json")
    req.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.loads(r.read() or b"null")


def words(text, pattern):
    return [w for w in re.split(r"[\s,]+", text or "") if re.fullmatch(pattern, w)]


def read(path):
    try:
        with open(path) as f:
            return f.read()
    except OSError:
        return ""


def scope(env):
    """What a run tested, as words: "smoke", "features/live". A run of only some rows is a word of its own, so that it
    neither closes nor is closed by a full run."""
    if env.get("OUTPOST_LAB_RAN"):
        return words(read(env["OUTPOST_LAB_RAN"]), r"[a-z]{1,20}")
    stages = words(env.get("OUTPOST_LAB_STAGES"), r"[a-z]{1,20}")
    tiers = words(env.get("OUTPOST_LAB_TIERS"), r"[a-z]{1,20}") or ["read"]
    some = " (some rows)" if (env.get("OUTPOST_LAB_ROWS") or "").strip() else ""
    out = []
    for s in stages:
        out += [f"features/{t}{some}" for t in tiers] if s == "features" else [s]
    return sorted(set(out))


def parse(body):
    m = MARK.search(body or "")
    try:
        d = json.loads(m[1]) if m else {}
        return {"open": [str(x) for x in d.get("open", [])], "runs": int(d.get("runs", 0)), "since": str(d.get("since", ""))}
    except (ValueError, TypeError):
        return {"open": [], "runs": 0, "since": ""}


def text(name, d, run, now, failed):
    lines = [f"The lab run **{name}** fails on the home network. Its log is only on the lab's own Gitea, and nothing from it is copied here.", "",
             f"- Not passed since it failed: {', '.join(f'`{x}`' for x in d['open']) or 'unknown'}",
             f"- Failed runs: {d['runs']}, the first at {d['since']}",
             f"- Newest failed run: number {run}, {now}"]
    if failed:
        lines.append(f"- Checks that failed in it: {', '.join(f'`{x}`' for x in failed)}")
    lines += ["", "This text changes with each run, and the issue closes when all of these have passed.",
              f"<!-- lab-issue: {json.dumps(d)} -->"]
    return "\n".join(lines) + FOOT


def main(env, call=github):
    token, name, state = env.get("OUTPOST_GITHUB_ISSUE_TOKEN", ""), env.get("OUTPOST_LAB_JOB", "Lab"), env.get("OUTPOST_LAB_STATE", "")
    if not token:
        print("OUTPOST_GITHUB_ISSUE_TOKEN is not set: a failed run opens no GitHub issue.")
        return 0
    if state not in ("success", "failure"):
        print(f"the run ended {state or 'without a status'}: no issue changed")
        return 0
    did = scope(env)
    if state == "success" and not did:
        print("this run tested nothing: no issue changed")
        return 0
    title, run = "Lab failure: " + name, "".join(re.findall(r"\d", env.get("GITHUB_RUN_NUMBER", ""))) or "?"
    now = time.strftime("%Y-%m-%d %H:%M UTC", time.gmtime())
    # Anyone may open an issue with this title in a public repository: only this token's own count.
    me = call(token, "GET", "/user")["login"]
    mine = []
    for page in range(1, 21):
        got = call(token, "GET", f"/repos/{REPO}/issues?state=open&creator={me}&per_page=100&page={page}")
        mine += got
        if len(got) < 100:
            break
    found = [i for i in mine if i["title"] == title and "pull_request" not in i and MARK.search(i.get("body") or "")]
    here = f"/repos/{REPO}/issues" + (f"/{found[0]['number']}" if found else "")
    d = parse(found[0]["body"]) if found else {"open": [], "runs": 0, "since": now}
    if state == "failure":
        d = {"open": sorted(set(d["open"]) | set(did)), "runs": d["runs"] + 1, "since": d["since"] or now}
        failed = words(read(env.get("OUTPOST_LAB_FAILED") or ""), r"[a-z0-9]{1,20}\.[a-z0-9-]{1,60}")
        body = {"body": text(name, d, run, now, failed)}
        if not found:
            body["title"] = title
        n = call(token, "PATCH" if found else "POST", here, body)
        print(f"{'updated' if found else 'opened'} issue #{n['number']}")
        return 0
    if not found:
        print("no open issue for this run")
        return 0
    left = [x for x in d["open"] if x not in did]
    if left:
        d["open"] = left
        new = re.sub(r"(?m)^- Not passed since it failed: .*$", lambda m: "- Not passed since it failed: " + ", ".join(f"`{x}`" for x in left), found[0]["body"])
        call(token, "PATCH", here, {"body": MARK.sub(lambda m: f"<!-- lab-issue: {json.dumps(d)} -->", new)})
        print(f"issue #{found[0]['number']} stays open for {', '.join(left)}")
        return 0
    call(token, "POST", here + "/comments", {"body": f"Passed again: run number {run}, {now}." + FOOT})
    call(token, "PATCH", here, {"state": "closed", "state_reason": "completed"})
    print(f"closed issue #{found[0]['number']}")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(dict(os.environ)))
    except (urllib.error.URLError, OSError, ValueError, KeyError) as e:
        print(f"the GitHub issue could not be kept up to date: {e} (is OUTPOST_GITHUB_ISSUE_TOKEN still valid?)", file=sys.stderr)
        sys.exit(1)
