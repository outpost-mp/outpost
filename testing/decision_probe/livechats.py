#!/usr/bin/env python3
"""Real project chats against a controller: does the project chat put each message where it belongs?

  OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... python3 livechats.py NODE_ID LABEL

Standard library only. Makes one throwaway project with six threads, sends 14 messages through the real
project chat (its real prompt), and records what each answer did: threads it wrote to or opened, tasks it
started, and the note the routing model leaves when it corrects something. Every message names NODE_ID, so no
model is loaded or swapped. It cancels the tasks it started and deletes its project and chats at the end,
also after an error. Writes live-<label>.json. The routing model's own picks are in the controller's log
("routing model: chat <id> -> ..."); the project chat's id is printed for finding them.
Run it once without a decision model in the library and once with it to compare.
"""
import json, os, ssl, sys, time, urllib.error, urllib.request

URL, TOKEN = os.environ["OUTPOST_LAB_URL"].rstrip("/"), os.environ["OUTPOST_LAB_TOKEN"]
CTX = ssl.create_default_context()
if os.environ.get("OUTPOST_LAB_CA"):
    CTX.load_verify_locations(os.environ["OUTPOST_LAB_CA"])
else:
    CTX.check_hostname, CTX.verify_mode = False, ssl.CERT_NONE  # lab controllers are self-signed

THREADS = {
    "login": ("Fix the 5 minute sign-out", "Users are signed out after 5 minutes. In two short lines, name likely causes."),
    "docs": ("Install guide for Windows and macOS", "In two short lines, outline an install guide for Windows and macOS."),
    "search": ("Why the search page is slow", "In two short lines, say what to check when a search page is slow."),
    "ci": ("Make the CI pipeline faster", "In two short lines, say how to make a Go CI pipeline faster."),
    "dark": ("Dark mode contrast on the table page", "In two short lines, say how to check dark mode contrast on a table page."),
    "audit": ("Security audit of the upload route", "In two short lines, say what a security audit of an upload route looks at."),
}
MESSAGES = [
    ("the race job is the slow one, about 14 min", "ci"),
    ("what port does HTTPS use by default?", "answer_here"),
    ("check the zip download route while you're at it", "audit"),
    ("add a function in util.py that formats a price with two decimals", "new_task"),
    ("the status dots are invisible in dark", "dark"),
    ("brew instructions would be nice for mac", "docs"),
    ("investigate how other recipe sites handle ingredient scaling and write up what you find", "new_thread"),
    ("it still happens in Firefox, the session is gone after a few minutes", "login"),
    ("which of the threads is about dark mode?", "answer_here"),
    ("it is mostly slow when the query has a wildcard", "search"),
    ("rename the function total in util.py to order_total", "new_task"),
    ("compare SQLite and Postgres for this app and recommend one", "new_thread"),
    ("thx", "answer_here"),
    ("don't forget to look at file names with ../ in them", "audit"),
]
DONE = ("done", "failed", "cancelled", "interrupted")

def call(method, path, body=None, timeout=120):
    req = urllib.request.Request(URL + path, None if body is None else json.dumps(body).encode(),
                                 {"Content-Type": "application/json", "Authorization": "Bearer " + TOKEN}, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=CTX) as r:
            raw, code = r.read(), r.status
    except urllib.error.HTTPError as e:
        raw, code = e.read(), e.code
    try:
        return code, json.loads(raw or b"null")
    except ValueError:
        return code, raw[:200].decode("utf-8", "replace")

def ok(method, path, body=None):
    code, res = call(method, path, body)
    if code != 200:
        raise RuntimeError(f"{method} {path}: {code} {str(res)[:200]}")
    return res

def idle(cid, limit=300):
    end = time.time() + limit
    while time.time() < end:
        ch = ok("GET", "/api/chats/" + cid)
        if not ch.get("busy"):
            return ch
        time.sleep(1)
    raise RuntimeError("chat still busy after %d s" % limit)

def ask(cid, text, node):
    """Send text and return (answer message, seconds). Outpost's own reports may be in between: find the answer by position."""
    for _ in range(60):
        n = len(idle(cid).get("messages") or [])
        t0 = time.time()
        code, res = call("POST", f"/api/chats/{cid}/messages", {"text": text, "node": node})
        if code == 200:
            break
        if code != 409:
            raise RuntimeError(f"send: {code} {str(res)[:200]}")
        time.sleep(2)
    else:
        raise RuntimeError("the chat never took the message")
    end = time.time() + 300
    while time.time() < end:
        ms = ok("GET", "/api/chats/" + cid).get("messages") or []
        at = next((i for i in range(max(0, n - 1), len(ms)) if ms[i]["role"] == "user" and ms[i].get("text") == text and not ms[i].get("auto")), None)
        if at is not None and at + 1 < len(ms) and ms[at + 1]["role"] == "assistant":
            return ms[at + 1], time.time() - t0
        time.sleep(0.5)
    raise RuntimeError("no answer in 300 s")

def stop_tasks(pid):
    for t in call("GET", "/api/tasks")[1] or []:
        if t.get("project_id") == pid and t.get("status") not in DONE:
            call("POST", f"/api/tasks/{t['id']}/cancel", {})

def main():
    node, label = sys.argv[1], sys.argv[2]
    pid, chats, rows = None, [], []
    try:
        pid = ok("POST", "/api/projects", {"name": "routing probe " + label})["id"]
        ok("POST", f"/api/projects/{pid}/file", {"path": "util.py", "content": "def total(prices):\n    return sum(prices)\n"})
        lead = ok("POST", "/api/chats", {"project_id": pid, "node": node, "text": "Hello. This is a small recipe web app. Just say hello back."})["id"]
        chats.append(lead)
        idle(lead)
        ids = {}
        for k, (title, text) in THREADS.items():
            ids[k] = ok("POST", "/api/chats", {"project_id": pid, "parent_id": lead, "node": node, "text": text})["id"]
            chats.append(ids[k])
            call("POST", f"/api/chats/{ids[k]}/meta", {"title": title})
            idle(ids[k])
        print("project chat:", lead, " threads:", json.dumps(ids), flush=True)
        names = {v: k for k, v in ids.items()}
        for text, want in MESSAGES:
            a, secs = ask(lead, text, node)
            to = a.get("threads") or []
            got = [names.get(t, "new_thread") for t in to] + ["new_task"] * len(a.get("tasks") or [])
            got = got or ["answer_here"]
            chats += [t for t in to if t not in chats]
            row = {"msg": text, "want": want, "got": got, "ok": got == [want], "note": a.get("note", ""), "error": a.get("error", ""),
                   "seconds": round(secs, 1), "model": a.get("model", ""), "text": (a.get("text") or "")[:300]}
            rows.append(row)
            print(f"{'ok ' if row['ok'] else 'BAD'} {secs:5.1f}s want {want:11} got {','.join(got):22} {text[:50]} | {row['note'][:140]} {row['error'][:100]}", flush=True)
            stop_tasks(pid)
    finally:
        json.dump(rows, open(f"live-{label}.json", "w"), indent=1)
        print(f"SUMMARY {label}: {sum(r['ok'] for r in rows)}/{len(rows)} right of {len(MESSAGES)}; corrected by the routing model: {sum('routing model' in r['note'] for r in rows)}")
        left = []
        if pid:
            stop_tasks(pid)
            known = call("GET", f"/api/chats?project={pid}")[1]
            if isinstance(known, list):
                chats += [c["id"] for c in known if c["id"] not in chats]
            for cid in reversed(chats):
                call("POST", f"/api/chats/{cid}/stop", {})
                code, _ = call("DELETE", "/api/chats/" + cid)
                if code not in (200, 404):
                    left.append(cid)
            for _ in range(30):
                code, _ = call("DELETE", "/api/projects/" + pid)
                if code in (200, 404):
                    break
                stop_tasks(pid)
                time.sleep(3)
            else:
                left.append(pid)
        print("cleaned up" if not left else "LEFT BEHIND: " + ", ".join(left))

if __name__ == "__main__":
    main()
