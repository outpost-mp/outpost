#!/usr/bin/env python3
"""Posts the commit status `lab/update` = success on the GitHub commit the lab controller runs.

Run by .gitea/workflows/lab.yml after a lab run whose stages included `update` passed. promote.yml
requires that status on dev's newest commit when the repository variable OUTPOST_REQUIRE_LAB is "true".

Needs OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN (read the controller's version) and OUTPOST_GITHUB_STATUS_TOKEN
(a fine-grained GitHub token for this repository only, with "Commit statuses: Read and write"). Without
the status token it says so and exits 0, so the lab run stays green and promotion simply is not gated.
The controller must be running a dev build (v<x.y.z>-dev.<n>, a prerelease of this repository); a stable
or hand-uploaded version has no dev commit to mark and is skipped.
"""
import json, os, re, ssl, sys, urllib.request

REPO = os.environ.get("OUTPOST_GITHUB_REPO", "outpost-mp/outpost")
API = os.environ.get("OUTPOST_GITHUB_API", "https://api.github.com").rstrip("/")


def http(url, token=None, body=None, ctx=None):
    req = urllib.request.Request(url, data=None if body is None else json.dumps(body).encode(),
                                 method="GET" if body is None else "POST")
    req.add_header("User-Agent", "outpost-lab-status")
    req.add_header("Accept", "application/vnd.github+json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(req, timeout=30, context=ctx) as r:
        return json.loads(r.read() or b"null")


def main():
    status_token = os.environ.get("OUTPOST_GITHUB_STATUS_TOKEN", "")
    if not status_token:
        print("OUTPOST_GITHUB_STATUS_TOKEN is not set: not posting a lab/update status (promotion is not gated by the lab).")
        return 0
    base, token = os.environ.get("OUTPOST_LAB_URL", "").rstrip("/"), os.environ.get("OUTPOST_LAB_TOKEN", "")
    if not base or not token:
        print("OUTPOST_LAB_URL and OUTPOST_LAB_TOKEN are needed to read the controller version", file=sys.stderr)
        return 1
    ctx = ssl.create_default_context()
    ctx.check_hostname, ctx.verify_mode = False, ssl.CERT_NONE  # the lab controller is self-signed; only its version is read
    req = urllib.request.Request(base + "/api/state")
    req.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(req, timeout=30, context=ctx) as r:
        version = json.loads(r.read()).get("version", "")
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+-[a-z0-9-]{1,12}\.[0-9]+", version):
        print(f"the lab controller runs {version!r}, not a dev build; no status posted")
        return 0
    ref = http(f"{API}/repos/{REPO}/git/ref/tags/v{version}")
    obj = ref["object"]
    sha = obj["sha"]
    if obj["type"] == "tag":  # an annotated tag points at the commit through one more object
        sha = http(f"{API}/repos/{REPO}/git/tags/{sha}")["object"]["sha"]
    http(f"{API}/repos/{REPO}/statuses/{sha}", status_token, {
        "state": "success", "context": "lab/update",
        "description": f"Lab update stage passed with the controller on {version}"[:140]})
    print(f"posted lab/update = success on {sha[:7]} (controller {version})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
