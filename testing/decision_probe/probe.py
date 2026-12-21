#!/usr/bin/env python3
"""Decision-model probe (survey idea 13). Standard library only.

Sends each labelled case in cases.json to a llama-server and reports accuracy and time.

  decision model:  python3 probe.py systemone http://127.0.0.1:9931 [--label NAME]
  chat model:      python3 probe.py chat http://HOST:PORT/v1 MODEL [--token T] [--label NAME]

systemone posts to <url>/v1/systemone (llama.cpp's decision endpoint). chat asks an ordinary chat
model the same question and reads the first option name in its answer, as a baseline.
Writes results-<label>.json next to this file and prints a summary. Read-only: it loads nothing.
"""
import json, os, re, ssl, statistics, sys, time, urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
CASEFILE = os.environ.get("PROBE_CASES", "cases.json")
CASES = json.load(open(os.path.join(HERE, CASEFILE)))

def questions():
    th = CASES["threads"]
    route = {k: v for k, v in th.items()}
    route["new_task"] = "New work that changes or adds files and fits none of the threads above"
    route["new_thread"] = "New review, investigation, research, comparison or design that fits none of the threads above (no file changes)"
    route["answer_here"] = "A short question, a status question or small talk to answer directly, with no new work"
    return {
        "route": ("The owner wrote this message in a project chat that has several threads of work. "
                  "Where does the message belong: in one of the existing threads, or somewhere new?", route,
                  "Owner's message in the project chat: "),
        "need": ("What kind of model should answer this chat message?",
                 {"coding": "Programming, code, scripts, software errors, servers, build tools or developer questions",
                  "general": "Everything else: writing, facts, advice, planning, everyday questions"},
                 "Chat message: "),
        "cad": ("Is the person asking us to make or change a physical 3D model (an OpenSCAD part to print), "
                "or for an ordinary answer in chat?",
                {"make_3d": "Make or change a 3D printable part or object now",
                 "answer": "Answer in chat: a question, advice, code, or something that is not a 3D part"},
                 "Chat message: "),
        "review": ("A coding assistant got this request about a code repository. Does it ask only for a review, "
                   "explanation or investigation, or does it ask for changes to files?",
                   {"review": "Only read, review, explain, investigate or report; change no files",
                    "change": "Change, add, fix or delete code or files (possibly after looking)"},
                   "Request: "),
    }

CTX = ssl.create_default_context()
CTX.check_hostname = False
CTX.verify_mode = ssl.CERT_NONE  # lab controllers use self-signed certificates

def post(url, body, token=None, timeout=120):
    h = {"Content-Type": "application/json"}
    if token:
        h["Authorization"] = "Bearer " + token
    req = urllib.request.Request(url, json.dumps(body).encode(), h)
    t0 = time.time()
    with urllib.request.urlopen(req, timeout=timeout, context=CTX) as r:
        out = json.load(r)
    return out, time.time() - t0

def ask_systemone(base, kind, msg, q, context=""):
    instr, crit, prefix = q
    state = (("Latest news in the project: " + context + "\n") if context else "") + prefix + msg
    body = {"state": state,
            "questions": {"q": {"type": "choice", "instructions": instr, "criteria": crit}}}
    out, dt = post(base.rstrip("/") + "/v1/systemone", body)
    a = out["answers"]["q"]
    return a["choice"], a.get("confidence"), a.get("probabilities"), dt, out.get("usage", {})

def ask_chat(base, model, token, kind, msg, q, context=""):
    instr, crit, prefix = q
    if context:
        prefix = "Latest news in the project: " + context + "\n" + prefix
    opts = "\n".join(f"- {k}: {v}" for k, v in crit.items())
    prompt = (f"{instr}\n\n{prefix}{msg}\n\nOptions:\n{opts}\n\n"
              "Reply with only the option name, nothing else.")
    body = {"model": model, "messages": [{"role": "user", "content": prompt}], "temperature": 0,
            "max_tokens": 400, "chat_template_kwargs": {"enable_thinking": False}}
    out, dt = post(base.rstrip("/") + "/chat/completions", body, token)
    text = out["choices"][0]["message"].get("content") or ""
    text = re.sub(r"(?s)<think>.*?</think>", "", text)
    found = [(text.find(k), k) for k in crit if text.find(k) >= 0]
    pick = min(found)[1] if found else "?"
    return pick, None, None, dt, out.get("usage", {})

def main():
    a = sys.argv[1:]
    if len(a) < 2 or a[0] not in ("systemone", "chat"):
        sys.exit(__doc__)
    mode, base = a[0], a[1]
    model = a[2] if mode == "chat" and len(a) > 2 else ""
    token = a[a.index("--token") + 1] if "--token" in a else os.environ.get("OUTPOST_LAB_TOKEN")
    label = a[a.index("--label") + 1] if "--label" in a else (model or "systemone")
    only = a[a.index("--only") + 1].split(",") if "--only" in a else None
    qs = questions()
    rows, summary = [], {}
    for kind, q in qs.items():
        if kind not in CASES or (only and kind not in only):
            continue
        ok = n = 0
        times, wrong = [], []
        for c in CASES[kind]:
            try:
                if mode == "systemone":
                    pick, conf, probs, dt, usage = ask_systemone(base, kind, c["msg"], q, c.get("context", ""))
                else:
                    pick, conf, probs, dt, usage = ask_chat(base, model, token, kind, c["msg"], q, c.get("context", ""))
            except Exception as e:  # report and go on: one failed call should not end the run
                pick, conf, probs, dt, usage = "ERROR: " + str(e)[:200], None, None, 0, {}
            n += 1
            good = pick == c["want"]
            ok += good
            if dt:
                times.append(dt)
            if not good:
                wrong.append({"msg": c["msg"], "want": c["want"], "got": pick, "conf": conf})
            rows.append({"kind": kind, "msg": c["msg"], "want": c["want"], "got": pick, "ok": good,
                         "confidence": conf, "probabilities": probs, "seconds": round(dt, 3), "usage": usage})
            print(f"{'ok ' if good else 'BAD'} {kind:6} {dt*1000:7.0f} ms  {pick:12} conf={conf}  {c['msg'][:60]}",
                  flush=True)
        # warm-up excluded: the first call can include loading
        t = sorted(times[1:] or times)
        summary[kind] = {"right": ok, "of": n, "median_ms": round(statistics.median(t) * 1000) if t else None,
                         "p95_ms": round(t[int(len(t) * 0.95) - 1] * 1000) if t else None, "wrong": wrong}
    res = {"label": label, "mode": mode, "base": base if "127.0.0.1" in base or "localhost" in base else "(remote)",
           "model": model, "summary": summary, "rows": rows}
    path = os.path.join(HERE, f"results-{re.sub(r'[^A-Za-z0-9_.-]', '_', label)}.json")
    json.dump(res, open(path, "w"), indent=1)
    print("\nSUMMARY", label)
    for k, s in summary.items():
        print(f"  {k:6} {s['right']:2}/{s['of']:2}  median {s['median_ms']} ms  p95 {s['p95_ms']} ms")
        for w in s["wrong"]:
            print(f"         want {w['want']:12} got {str(w['got'])[:20]:20} conf={w['conf']}  {w['msg'][:70]}")
    print("wrote", path)

if __name__ == "__main__":
    main()
