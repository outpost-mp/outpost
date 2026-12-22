# The lab "attack" stage (testing/lab_attack.py) against the local rig, then checks it cleaned up after itself.
# Run after `sh testing/e2e/run.sh up`. No browser. The two test accounts "lab-attacker" and "lab-victim" stay, switched off
# (accounts cannot be deleted).
import json, os, ssl, subprocess, sys, urllib.request, http.cookiejar
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
def call(path, body=None):
    r = urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"})
    return json.load(op.open(r))
call("/api/login", {"password": pw})
made = call("/api/apitokens", {"name": "lab attack e2e", "scope": ""})
env = {k: v for k, v in os.environ.items() if k != "GITHUB_EVENT_NAME"}  # nightly sets "schedule", which the stage refuses on a real cluster
env = dict(env, OUTPOST_LAB_URL=U, OUTPOST_LAB_TOKEN=made["token"], OUTPOST_LAB_PASSWORD=pw, OUTPOST_LAB_STAGES="attack", OUTPOST_LAB_INSECURE="1")
here = os.path.dirname(os.path.abspath(__file__))
r = subprocess.run([sys.executable, os.path.join(here, "..", "lab_smoke.py")], env=env)
op.open(urllib.request.Request(U + "/api/apitokens/" + made["id"], method="DELETE"))
assert r.returncode == 0, "the attack stage found something on the rig (see the FAIL lines above)"
users = call("/api/users"); users = users.get("users", users) if isinstance(users, dict) else users
for name in ("lab-attacker", "lab-victim"):
    u = [x for x in users if x["name"] == name]
    assert u and u[0].get("disabled") and u[0].get("role") == "user", f"{name} should be left switched off, as a plain account"
assert not [n for n in call("/api/state")["nodes"] if "lab-rogue-node" in (n.get("name") or "")], "the rogue node record was left behind"
left = [t["name"] for t in call("/api/apitokens") if t["name"].startswith("lab-attack-")]
for path, key in (("/api/chats", "title"), ("/api/projects", "name"), ("/api/templates", "name"), ("/api/groups", "name")):
    left += [i[key] for i in call(path) if i.get(key, "").startswith("lab-attack-")]
left += [m["text"] for m in call("/api/memory")["memories"] if m["text"].startswith("lab-attack-")]
# The victim's own items: sign in as the victim through a fresh invite link and look at its lists.
vid = [x for x in users if x["name"] == "lab-victim"][0]["id"]
call(f"/api/users/{vid}", {"disabled": False, "role": "user"})
link = call(f"/api/users/{vid}/invite", {})["invite"].rsplit("/", 1)[1]
admin_op = op
op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
import secrets
call("/api/invite/" + link, {"password": secrets.token_urlsafe(24)})
for path, key in (("/api/chats", "title"), ("/api/projects", "name"), ("/api/templates", "name"), ("/api/groups", "name"), ("/api/tasks", "prompt")):
    left += ["victim: " + str(i.get(key)) for i in call(path) if str(i.get(key, "")).startswith("lab-attack-")]
left += ["victim: " + m["text"] for m in call("/api/memory")["memories"] if m["text"].startswith("lab-attack-")]
left += ["victim: " + s["name"] for s in call("/api/stash")["stashes"] if s["name"].startswith("lab-attack-")]
op = admin_op
call(f"/api/users/{vid}", {"disabled": True, "role": "user"})
assert not left, f"left behind: {left}"
print("attack ok")
