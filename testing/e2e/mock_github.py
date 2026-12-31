# A stand-in for GitHub: git over http and the parts of the REST API that projects use, against bare repositories
# in a folder. For walking through a repository project on the rig (gitwalk.py).
#
#   python3 mock_github.py <folder> [port]
#
# Tokens say what happens: "good" may do everything, "readonly" may read but not push or open pull requests,
# "nochecks" may not read checks, anything else is refused. The file <folder>/checks says what every commit's
# checks say: "success" (default), "failure", "pending" or "none", <folder>/checks-<commit> what that one's say. The file <folder>/comments holds what reviewers
# wrote on every pull request, as {"lines": [...], "reviews": [...], "talk": [...]} in the API's own shape.
import base64, json, os, re, subprocess, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

ROOT = os.path.abspath(sys.argv[1])
PORT = int(sys.argv[2]) if len(sys.argv) > 2 else 18710
PULLS = []  # {number, owner, repo, head, base, title, body, merged, state}
ENV = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}


def git(repo, *a):
    r = subprocess.run(["git", "-c", "safe.directory=*", "-c", "user.name=stub", "-c", "user.email=stub@example.local", "--git-dir", repo, *a], env=ENV, capture_output=True, text=True)
    return r.returncode, r.stdout.strip()


def comments(kind):
    try:
        return json.load(open(ROOT + "/comments")).get(kind, [])
    except OSError:
        return []


def checks(sha=""):
    for name in ["/checks-" + sha, "/checks"] if re.fullmatch("[0-9a-f]{40}", sha) else ["/checks"]:
        try:
            return open(ROOT + name).read().strip()
        except OSError:
            pass
    return "success"


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"

    def log_message(self, fmt, *a):
        sys.stderr.write("%s %s\n" % (self.token(), fmt % a))

    def token(self):
        kind, _, val = self.headers.get("Authorization", "").partition(" ")
        if kind == "Basic":
            return base64.b64decode(val).decode().partition(":")[2]
        return val

    def send(self, code, body=None, kind="application/json", headers=()):
        data = body if isinstance(body, bytes) else json.dumps(body if body is not None else {}).encode()
        self.send_response(code)
        self.send_header("content-type", kind)
        self.send_header("content-length", str(len(data)))
        for k, v in headers:
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(data)

    def body(self):
        return self.rfile.read(int(self.headers.get("content-length") or 0))

    def gitsmart(self, path, query, data):
        tok = self.token()
        if tok not in ("good", "readonly", "nochecks"):
            return self.send(401, b"Invalid username or token.\n", "text/plain", [("www-authenticate", 'Basic realm="GitHub"')])
        if tok == "readonly" and (path.endswith("git-receive-pack") or "git-receive-pack" in query):
            return self.send(403, b"Write access to repository not granted.\n", "text/plain")
        env = {**ENV, "GIT_PROJECT_ROOT": ROOT, "GIT_HTTP_EXPORT_ALL": "1", "PATH_INFO": path, "QUERY_STRING": query, "REQUEST_METHOD": self.command,
               "CONTENT_TYPE": self.headers.get("content-type", ""), "REMOTE_USER": "stub", "GIT_PROTOCOL": self.headers.get("git-protocol", ""),
               "HTTP_CONTENT_ENCODING": self.headers.get("content-encoding", ""), "CONTENT_LENGTH": str(len(data))}
        out = subprocess.run(["git", "-c", "safe.directory=*", "-c", "http.receivepack=true", "http-backend"], input=data, env=env, capture_output=True).stdout
        head, _, rest = out.partition(b"\r\n\r\n")
        code, hdrs = 200, []
        for line in head.decode().split("\r\n"):
            k, _, v = line.partition(": ")
            if k.lower() == "status":
                code = int(v.split()[0])
            elif k:
                hdrs.append((k, v))
        self.send_response(code)
        for k, v in hdrs:
            self.send_header(k, v)
        self.send_header("content-length", str(len(rest)))
        self.end_headers()
        self.wfile.write(rest)

    def pull(self, p):
        repo = f"{ROOT}/{p['owner']}/{p['repo']}.git"
        rc, sha = git(repo, "rev-parse", "-q", "--verify", "refs/heads/" + p["head"])
        sha = sha if rc == 0 else p.get("sha", "")
        mergeable = git(repo, "merge-tree", "--write-tree", p["base"], sha)[0] == 0 if not p["merged"] else None
        full = f"{p['owner']}/{p['repo']}"
        return {"number": p["number"], "title": p["title"], "body": p["body"], "state": p["state"], "merged": p["merged"], "draft": False,
                "html_url": f"https://github.com/{full}/pull/{p['number']}", "mergeable": mergeable,
                "mergeable_state": "clean" if mergeable else "dirty", "merge_commit_sha": p.get("merge_sha", ""),
                "head": {"ref": p["head"], "sha": sha, "repo": {"full_name": full}}, "base": {"ref": p["base"]}}

    def api(self, method, path, q, data):
        tok = self.token()
        m = re.match(r"/repos/([^/]+)/([^/]+)(/.*)?$", path)
        if m and not os.path.isdir(f"{ROOT}/{m[1]}/{m[2]}.git"):
            return self.send(404, {"message": "Not Found"})  # also what releases and llama.cpp are asked for: none here
        if tok not in ("good", "readonly", "nochecks"):
            return self.send(401, {"message": "Bad credentials"})
        if path == "/user":
            return self.send(200, {"login": "octo", "id": 7, "email": None})
        if path == "/graphql":  # asked which review threads are resolved: none are
            return self.send(200, {"data": {}})
        if not m:
            return self.send(404, {"message": "Not Found"})
        owner, name, rest = m[1], m[2], m[3] or ""
        repo = f"{ROOT}/{owner}/{name}.git"
        mine = [p for p in PULLS if (p["owner"], p["repo"]) == (owner, name)]
        no = {"message": "Resource not accessible by personal access token"}
        if not rest:
            return self.send(200, {"allow_squash_merge": True, "allow_merge_commit": True, "full_name": f"{owner}/{name}"})
        if rest == "/pulls" and method == "GET":
            want = q.get("state", ["open"])[0]
            head = q.get("head", [""])[0].partition(":")[2]
            return self.send(200, [self.pull(p) for p in reversed(mine) if (want == "all" or p["state"] == want) and (not head or p["head"] == head)])
        if rest == "/pulls" and method == "POST":
            if tok == "readonly":
                return self.send(403, no)
            b = json.loads(data)
            if any(p["head"] == b["head"] and p["state"] == "open" for p in mine):
                return self.send(422, {"message": "Validation Failed", "errors": [{"message": f"A pull request already exists for {owner}:{b['head']}."}]})
            p = {"number": len(PULLS) + 1, "owner": owner, "repo": name, "head": b["head"], "base": b["base"], "title": b["title"], "body": b.get("body", ""), "merged": False, "state": "open"}
            PULLS.append(p)
            return self.send(201, self.pull(p))
        c = re.match(r"/(pulls|issues)/\d+/(comments|reviews)$", rest)
        if c and method == "GET":
            return self.send(200, comments("talk" if c[1] == "issues" else "reviews" if c[2] == "reviews" else "lines"))
        m = re.match(r"/pulls/(\d+)(/merge)?$", rest)
        if m:
            p = next((p for p in mine if p["number"] == int(m[1])), None)
            if not p:
                return self.send(404, {"message": "Not Found"})
            if not m[2]:
                return self.send(200, self.pull(p))
            if tok == "readonly":
                return self.send(403, no)
            v = self.pull(p)
            if json.loads(data).get("sha") != v["head"]["sha"]:
                return self.send(409, {"message": "Head branch was modified."})
            rc, tree = git(repo, "merge-tree", "--write-tree", p["base"], v["head"]["sha"])
            if rc:
                return self.send(405, {"message": "Pull Request is not mergeable"})
            sha = git(repo, "commit-tree", tree.split("\n")[0], "-p", p["base"], "-m", p["title"])[1]
            git(repo, "update-ref", "refs/heads/" + p["base"], sha)
            p.update(merged=True, state="closed", merge_sha=sha, sha=v["head"]["sha"])
            return self.send(200, {"merged": True, "sha": sha})
        state = checks(rest.split("/")[2] if rest.startswith("/commits/") else "")
        if rest.startswith("/commits/") or rest.startswith("/actions/"):
            if tok == "nochecks":
                return self.send(403, no)
        if rest.endswith("/check-runs"):
            runs = [] if state == "none" else [{"id": 1, "name": "test", "app": {"slug": "github-actions"}, "status": "in_progress" if state == "pending" else "completed",
                    "conclusion": None if state == "pending" else state, "output": {"title": "Tests", "summary": "1 test failed" if state == "failure" else ""}}]
            return self.send(200, {"total_count": len(runs), "check_runs": runs})
        if rest.endswith("/status"):
            return self.send(200, {"total_count": 0, "statuses": []})
        if rest == "/actions/jobs/1/logs":
            return self.send(200, b"FAIL: test_count_words\nAssertionError: 1 != 2\n", "text/plain")
        return self.send(404, {"message": "Not Found"})

    def handle_any(self):
        u = urlsplit(self.path)
        data = self.body()
        if ".git/" in u.path:
            return self.gitsmart(u.path, u.query, data)
        if u.path.startswith("/gh/"):
            return self.api(self.command, u.path[3:], parse_qs(u.query), data)
        self.send(404, {"message": "Not Found"})

    do_GET = do_POST = do_PUT = handle_any


ThreadingHTTPServer(("127.0.0.1", PORT), H).serve_forever()
