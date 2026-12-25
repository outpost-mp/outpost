#!/usr/bin/env python3
"""Asks a running decision model where each message of followups.json belongs, as Outpost asks it, and writes the
answers back into the file (choice, conf), where TestFollowUpNumbers reads them. Standard library only.

  python3 followups.py http://127.0.0.1:9931 [FROM TO]
"""
import json, os, sys, time, urllib.request

FILE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "followups.json")
QUESTION = "The owner wrote this message in a project chat that has several threads of work. Where does the message belong: in one of the existing threads, or somewhere new?"
FIXED = {
    "new_task": "New work that changes or adds files and fits none of the threads above",
    "new_thread": "New review, investigation, research, comparison or design that fits none of the threads above (no file changes)",
    "answer_here": "A short question, a status question or small talk to answer directly, with no new work",
}


def main():
    if len(sys.argv) not in (2, 4):
        sys.exit(__doc__)
    data = json.load(open(FILE))
    cases = data["cases"]
    first, last = (int(sys.argv[2]), int(sys.argv[3])) if len(sys.argv) == 4 else (0, len(cases))
    for c in cases[first:last]:
        s = data["situations"][c["in"]]
        options = {"thread_1": f"{s['title']} [{s['state']}]" + (": " + s["last"][:160] if s["last"] else ""), **FIXED}
        state = f"Latest news in the project: {s['news']}\nOwner's message in the project chat: {c['msg']}"
        body = {"state": state, "questions": {"q": {"type": "choice", "instructions": QUESTION, "criteria": options}}}
        t0 = time.time()
        req = urllib.request.Request(sys.argv[1].rstrip("/") + "/v1/systemone", json.dumps(body).encode(), {"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=120) as r:
            a = json.load(r)["answers"]["q"]
        c["choice"], c["conf"] = a["choice"], round(a["confidence"], 3)
        print(f"{c['want']:6} {c['choice']:11} {c['conf']:.2f} {time.time() - t0:5.1f} s  {c['msg']}", flush=True)
    json.dump(data, open(FILE, "w"), indent=1, ensure_ascii=False)


if __name__ == "__main__":
    main()
