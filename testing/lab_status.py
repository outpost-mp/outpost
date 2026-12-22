#!/usr/bin/env python3
"""Posts a commit status on the GitHub commit the lab controller runs.

Run by .gitea/workflows/lab.yml after every run. Two statuses:
  lab/update    = success, only after a run whose stages included `update` passed (OUTPOST_LAB_CONTEXT=lab/update,
                  the default). promote.yml requires it on dev's newest commit when OUTPOST_REQUIRE_LAB is "true".
  lab/features  = success or failure for a default read-only run, nightly or by hand (OUTPOST_LAB_CONTEXT=lab/features,
                  OUTPOST_LAB_STATE=the job's status; anything but success posts failure), so the dev commit the controller runs shows what the lab said about it.

Needs OUTPOST_LAB_URL, OUTPOST_LAB_TOKEN (read the controller's version) and OUTPOST_GITHUB_STATUS_TOKEN
(a fine-grained GitHub token for this repository only, with "Commit statuses: Read and write"). Without
the status token it says so and exits 0, so the lab run stays green and promotion simply is not gated.
The controller must be running a dev build (v<x.y.z>-dev.<n>, a prerelease of this repository); a stable
or hand-uploaded version has no dev commit to mark and is skipped.
"""
import hashlib, json, os, re, socket, sys, urllib.error, urllib.parse, urllib.request

from lab_tls import PinnedContext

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
    ctx = PinnedContext()  # the lab controller is self-signed: pinned below
    u = urllib.parse.urlparse(base)
    fp = os.environ.get("OUTPOST_LAB_FINGERPRINT", "").replace(":", "").strip().lower()
    if u.scheme == "https" and (fp or os.environ.get("OUTPOST_LAB_INSECURE") != "1"):
        with socket.create_connection((u.hostname, u.port or 443), timeout=15) as raw:
            with ctx.wrap_socket(raw, server_hostname=u.hostname) as tls:
                got = hashlib.sha256(tls.getpeercert(binary_form=True)).hexdigest()
        if got != fp:
            print("OUTPOST_LAB_FINGERPRINT is not set or does not match the controller's certificate; "
                  "not sending the token.", file=sys.stderr)
            return 1
        ctx.pin = fp
    req = urllib.request.Request(base + "/api/state")
    req.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(req, timeout=30, context=ctx) as r:
        version = json.loads(r.read()).get("version", "")
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+-[a-z0-9-]{1,12}\.[0-9]+", version):
        print(f"the lab controller runs {version!r}, not a dev build; no status posted")
        return 0
    try:
        ref = http(f"{API}/repos/{REPO}/git/ref/tags/v{version}")
    except urllib.error.HTTPError as e:
        if e.code != 404:
            raise
        # Old dev tags are removed after a release. A cluster still on such a build has no commit to mark;
        # that says nothing about the run, so it must not turn the run red.
        print(f"the tag v{version} is no longer on GitHub (old dev builds are removed after a release); no status posted")
        return 0
    obj = ref["object"]
    sha = obj["sha"]
    if obj["type"] == "tag":  # an annotated tag points at the commit through one more object
        sha = http(f"{API}/repos/{REPO}/git/tags/{sha}")["object"]["sha"]
    context = os.environ.get("OUTPOST_LAB_CONTEXT", "lab/update")
    state = "success" if os.environ.get("OUTPOST_LAB_STATE", "success") == "success" else "failure"  # job.status may also be cancelled
    if context not in ("lab/update", "lab/features"):
        print("OUTPOST_LAB_CONTEXT must be lab/update or lab/features", file=sys.stderr)
        return 1
    what = "Lab update stage" if context == "lab/update" else "Lab read-only run"
    http(f"{API}/repos/{REPO}/statuses/{sha}", status_token, {
        "state": state, "context": context,
        "description": f"{what} {'passed' if state == 'success' else 'failed'} with the controller on {version}"[:140]})
    print(f"posted {context} = {state} on {sha[:7]} (controller {version})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
