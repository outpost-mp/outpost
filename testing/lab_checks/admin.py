"""Write tier, people and backup (rows 4, 26 to 29, 52, 53). There is no delete for users: the one test user is disabled again."""
import json
from . import check, Skip

USER = "lab-test-user"


@check("admin.user-lifecycle", "write")
def user_lifecycle(x):
    x.admin("GET", "/api/users")  # skips here without a sign-in
    code, raw = x.admin_raw("POST", "/api/users", {"name": USER, "role": "user"})
    res = json.loads(raw or b"null")
    if code == 409:  # left from an earlier run (disabled): reuse it
        users = x.admin("GET", "/api/users")
        users = users.get("users", users) if isinstance(users, dict) else users
        uid = [u for u in users if u.get("name") == USER][0]["id"]
    else:
        assert code == 200, f"{code}: {res}"
        uid = res["user"]["id"]
        assert res.get("invite", "").startswith("/#/invite/"), res
    x.later(lambda: x.admin("POST", f"/api/users/{uid}", {"disabled": True, "role": "user"}), "disable the test user")
    x.admin("POST", f"/api/users/{uid}", {"disabled": False, "paid": False})
    users = x.admin("GET", "/api/users")
    users = users.get("users", users) if isinstance(users, dict) else users
    me = [u for u in users if u["id"] == uid][0]
    assert me["role"] == "user" and not me.get("disabled"), me
    x.admin("POST", f"/api/users/{uid}/invite", {})


@check("admin.project-sharing", "write")
def project_sharing(x):
    users = x.admin("GET", "/api/users")
    users = users.get("users", users) if isinstance(users, dict) else users
    t = [u for u in users if u.get("name") == USER]
    if not t:
        raise Skip("run admin.user-lifecycle first (it creates the test user)")
    uid = t[0]["id"]
    pid = x.ok("POST", "/api/projects", {"name": x.name + " shared"})["id"]
    x.later(lambda: x.call("DELETE", f"/api/projects/{pid}"), "delete project")
    rows = x.ok("POST", f"/api/projects/{pid}/share", {"user_id": uid, "role": "use"})
    assert any(r.get("user_id") == uid or r.get("id") == uid for r in rows), rows
    x.ok("POST", f"/api/projects/{pid}/share", {"user_id": uid, "role": "edit"})
    x.ok("DELETE", f"/api/projects/{pid}/share/{uid}")


@check("admin.backup", "write")
def backup(x):
    code, body = x.admin_raw("POST", "/api/backup", {"passphrase": "lab-test-passphrase"}, timeout=300)
    assert code == 200 and len(body) > 100, f"backup returned {code} with {len(body)} bytes"
    assert b"lab-test-passphrase" not in body
