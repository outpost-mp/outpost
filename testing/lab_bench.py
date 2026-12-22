"""Lab stage "benchmark": how fast each node loads a model, gives its first word, reads a prompt and writes an answer.

This stage CHANGES the cluster while it runs: on each node, one after another, it unloads and loads the model a few
times, then puts the node's own model back with the settings it had. It runs only when OUTPOST_LAB_STAGES contains
"benchmark"; lab_smoke.py refuses it on a scheduled run. Run it on an idle cluster: other work makes the figures worse.

The method is the one of the speed study of 2026-12-21 (docs/roadmap/faster-loads-and-first-tokens.md): load, a very
short chat, then a prompt of about 2,600 tokens, timed from the client over the streamed /v1 API.

  load_s        from asking for the load until the node's load operation turns ready (the file is already on the node)
  first_chat_s  from sending the first short chat after a load to its first word
  ttft_s        from sending the long prompt to its first word
  prompt_tps    the long prompt's tokens divided by ttft_s
  gen_tps       writing speed of the answer to the long prompt, as the node measured it

Each figure is the median of OUTPOST_LAB_BENCH_RUNS rounds. One untimed round goes first: it brings the file into the
disk cache and lets Outpost's own first-load speed checks finish. The results are compared with the committed history
(testing/bench/history.jsonl). A node that looks slower is measured a second time and only fails the run when it is
slower both times.

Environment:
  OUTPOST_LAB_BENCH_NODES    nodes to measure, comma-separated names (default: every online node with a model loaded)
  OUTPOST_LAB_BENCH_MODEL    library model to load with Outpost's default settings (default: the model each node has
                             loaded, with that node's own settings). It must be on the node's disk already.
  OUTPOST_LAB_BENCH_RUNS     rounds per node (default 3)
  OUTPOST_LAB_BENCH_OUT      write the results here, one JSON line per node (default bench-results.jsonl)
  OUTPOST_LAB_BENCH_HISTORY  compare with this file instead of testing/bench/history.jsonl
  OUTPOST_LAB_BENCH_TIMEOUT  seconds one load or one answer may take (default 900)
  OUTPOST_LAB_CLUSTER        "main" (default) or "lab2": results of two clusters are never compared
"""
import hashlib
import json
import os
import statistics
import time
import urllib.error
import urllib.request

import bench_history
import lab_pool

POLL = 0.25  # a small model loads in about a second
MIN_GEN = 48  # fewer answer tokens than this give no usable writing speed
PARAGRAPH = ("A cluster of home computers can share the work of running language models. One machine keeps the list of "
             "jobs and the others ask it for something to do. When a machine goes away its job is given to another, and "
             "when it comes back it asks again. The slow part is seldom the network: it is reading the model from disk, "
             "then reading the question, and only then writing the answer one word at a time. ")
LONG = PARAGRAPH * 33  # about 2,600 tokens


class Failed(Exception):
    pass


def node_code(n):
    """What the public history calls a node: never its name. It changes with the CPU or the graphics cards, so a node
    whose hardware was changed starts a new series instead of showing up as a regression."""
    h = n.get("hello") or {}
    cpu, gpus = h.get("cpu") or {}, [g.get("name", "") for g in h.get("gpus") or []]
    raw = json.dumps([n.get("id"), cpu.get("model"), cpu.get("threads"), gpus])
    return ("gpu-" if gpus else "cpu-") + hashlib.sha256(raw.encode()).hexdigest()[:6]


def agent_version(n, st):
    """The Outpost version the node itself runs: it can differ from the controller's while an update rolls out."""
    return (n.get("hello") or {}).get("agent_version") or st.get("version") or "?"


def settings_code(body):
    """"default" for a load with the model's name alone, else a short code of the settings used."""
    rest = {k: v for k, v in body.items() if k != "name"}
    return "default" if not rest else "set-" + hashlib.sha256(json.dumps(rest, sort_keys=True).encode()).hexdigest()[:6]


def _get_state(lab):
    st = lab_pool._state(lab)
    if not st:
        raise Failed("the controller did not answer /api/state")
    return st


def _why_not(st, n):
    """Why this node cannot be measured now, or ""."""
    hb = n.get("heartbeat") or {}
    if not n.get("online"):
        return "offline"
    if n.get("lending_to") or n.get("pool_names"):
        return "in a memory pool"
    if hb.get("engine") or (n.get("hello") or {}).get("attach"):
        return "runs a model server other than llama.cpp"
    if hb.get("paused"):
        return "paused"
    if n.get("running_jobs") or hb.get("running_jobs") or hb.get("inference_busy") or n.get("benching"):
        return "busy"
    if st.get("transfers"):  # to any node: it takes the controller's disk and network
        return "a file transfer is running: " + str(st["transfers"][0])
    return ""


def _wait_idle(lab, node_id, timeout=300):
    """After a load Outpost may time the model itself (benchLoop, the placement checks): let that finish."""
    quiet, end = 0, time.time() + timeout
    while time.time() < end:
        st = _get_state(lab)
        n = next((x for x in st.get("nodes") or [] if x.get("id") == node_id), {})
        why = _why_not(st, n)
        if why == "offline":
            raise Failed("the node went offline")
        quiet = quiet + 1 if not why else 0
        if quiet >= 3:
            return
        time.sleep(1)
    raise Failed(f"the node was not idle within {timeout} s")


def _unload(lab, n, timeout):
    code, res = lab.call("POST", f"/api/nodes/{n['id']}/unload", {})
    if code != 200:
        raise Failed(f"unload returned {code}: {str(res)[:200]}")
    end = time.time() + timeout
    while time.time() < end:
        if not lab_pool._loaded(lab_pool._find(_get_state(lab), n["name"])):
            return
        time.sleep(POLL)
    raise Failed("the model was still loaded after the unload")


def _load(lab, n, body, timeout):
    """Loads the model and returns the seconds until the node reported it ready."""
    before = lab_pool._op(_get_state(lab), n["id"]).get("updated")
    t0 = time.monotonic()
    code, res = lab.call("POST", f"/api/nodes/{n['id']}/load", body)
    if code != 200:
        raise Failed(f"load returned {code}: {(res or {}).get('error', res)}")
    while time.monotonic() - t0 < timeout:
        op = lab_pool._op(_get_state(lab), n["id"])
        took = time.monotonic() - t0
        if op.get("updated") != before and op.get("op") == "model.load" and op.get("target") == body["name"]:
            if op.get("state") == "ready":
                return took
            if op.get("state") == "failed":
                raise Failed(f"load failed: {op.get('error') or 'no detail'}")
        time.sleep(POLL)
    raise Failed(f"the load was not ready within {timeout} s")


def _chat(lab, model, text, max_tokens, timeout):
    """One streamed answer: seconds to the first word (thinking counts), and the token counts and speed reported."""
    body = {"model": model, "stream": True, "store": False, "temperature": 0, "seed": 1, "max_tokens": max_tokens,
            "chat_template_kwargs": {"enable_thinking": False}, "messages": [{"role": "user", "content": text}]}
    req = urllib.request.Request(lab.BASE + "/v1/chat/completions", json.dumps(body).encode(), method="POST",
                                 headers={"Authorization": "Bearer " + lab.TOKEN, "Content-Type": "application/json"})
    first = last = None
    timings, thought = {}, False
    t0 = time.monotonic()
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=lab.CTX) as r:
            for raw in r:
                raw = raw.strip()
                if not raw.startswith(b"data:") or raw == b"data: [DONE]":
                    continue
                ev = json.loads(raw[5:])
                if ev.get("error"):
                    raise Failed(f"the answer ended with an error: {str(ev['error'])[:200]}")
                timings = ev.get("timings") or timings
                for c in ev.get("choices") or []:
                    d = c.get("delta") or {}
                    thought = thought or bool(d.get("reasoning_content"))
                    if d.get("content") or d.get("reasoning_content"):
                        last = time.monotonic()
                        first = first or last
    except urllib.error.HTTPError as e:
        raise Failed(f"chat returned {e.code}: {e.read()[:200].decode(errors='replace')}") from None
    except (OSError, ValueError) as e:
        raise Failed(f"chat failed: {e}") from None
    if first is None or not timings:
        raise Failed("the answer had no text or no timings")
    toks, tps = timings.get("completion_tokens") or 0, timings.get("tokens_per_second") or 0
    if thought and last > first:  # the node's figure starts at the answer but counts the thinking too
        tps = (toks - 1) / (last - first)
    return {"ttft": first - t0, "tps": tps, "gen": toks, "prompt": timings.get("prompt_tokens") or 0,
            "cached": timings.get("cached_tokens") or 0}


def _round(lab, n, body, timeout):
    _unload(lab, n, timeout)
    took = _load(lab, n, body, timeout)
    # The code in front makes every prompt new, so none of it comes from the prompt cache.
    short = _chat(lab, body["name"], f"[{os.urandom(4).hex()}] Say hello in five words.", 32, timeout)
    _wait_idle(lab, n["id"])
    long = _chat(lab, body["name"], f"[{os.urandom(4).hex()}] {LONG}\n\nExplain the text above in about 200 words.", 128, timeout)
    if long["gen"] < MIN_GEN:
        raise Failed(f"the answer was only {long['gen']} tokens long, too short to time")
    if long["cached"] > long["prompt"] / 10:
        raise Failed(f"{long['cached']} of {long['prompt']} prompt tokens came from the cache, so the reading speed means nothing")
    return {"load_s": took, "first_chat_s": short["ttft"], "ttft_s": long["ttft"], "gen_tps": long["tps"],
            "prompt_tps": (long["prompt"] - long["cached"]) / long["ttft"], "prompt_tokens": long["prompt"], "gen_tokens": long["gen"]}


def _measure(lab, n, body, runs, timeout, warm=True):
    if warm:
        _round(lab, n, body, timeout)
        _wait_idle(lab, n["id"])
    rounds = []
    for i in range(runs):
        r = _round(lab, n, body, timeout)
        rounds.append(r)
        lab.say("info", f"{n['name']} round {i + 1}: load {r['load_s']:.1f} s, first chat {r['first_chat_s']:.2f} s, first word "
                        f"{r['ttft_s']:.2f} s, reads {r['prompt_tps']:.0f} tok/s, writes {r['gen_tps']:.1f} tok/s")
        _wait_idle(lab, n["id"])
    out = {k: round(statistics.median(r[k] for r in rounds), 2) for k in bench_history.METRICS}
    return {**out, **{k: int(statistics.median(r[k] for r in rounds)) for k in ("prompt_tokens", "gen_tokens")}, "runs": runs}


def _better(a, b):
    """Per figure the better of two measurements: noise only ever makes a node slower."""
    out = dict(a)
    for m, (_, _, higher, _, _) in bench_history.METRICS.items():
        out[m] = (max if higher else min)(a[m], b[m])
    return out


def _pick(lab, st, names, model):
    """[(node, load body)] to measure; says why a node is left out, and fails for one that was asked for by name."""
    out = []
    nodes = st.get("nodes") or []
    for name in names:
        if not lab_pool._find(st, name):
            lab.fail(f"benchmark: no node called {name}")
    for n in nodes:
        asked = n.get("name", "").lower() in {x.lower() for x in names}
        if names and not asked:
            continue
        had = lab_pool._loaded(n)
        want = model or had
        why = _why_not(st, n)
        if not why and not want:
            why = "no model loaded"
        if not why and want not in {m.get("name") for m in (n.get("hello") or {}).get("models") or []}:
            why = f"{want} is not on its disk (load it there once first)"
        same = [o["name"] for o in nodes if o is not n and o.get("online") and lab_pool._loaded(o) == want]
        if not why and same:
            # /v1 picks any node with the model, so the answer could come from the other one.
            why = f"{want} is also loaded on {', '.join(same)}, which could answer instead; unload it there or choose another model"
        if why:
            (lab.fail if asked else lambda t: lab.say("warn", t))(f"benchmark: {n.get('name')} not measured: {why}")
            continue
        prefs = n.get("load_prefs") or {}
        body = {"name": want} if model or prefs.get("name") != want else lab_pool.load_body(prefs)
        out.append((n, body))
    return out


def run(lab, st):
    names = [x.strip() for x in os.environ.get("OUTPOST_LAB_BENCH_NODES", "").split(",") if x.strip()]
    model = os.environ.get("OUTPOST_LAB_BENCH_MODEL", "").strip()
    runs = max(1, int(os.environ.get("OUTPOST_LAB_BENCH_RUNS", "") or 3))
    timeout = int(os.environ.get("OUTPOST_LAB_BENCH_TIMEOUT", "") or 900)
    cluster = os.environ.get("OUTPOST_LAB_CLUSTER", "").strip() or "main"
    try:
        history = bench_history.load(os.environ.get("OUTPOST_LAB_BENCH_HISTORY") or bench_history.HISTORY)
    except bench_history.BadHistory as e:
        lab.fail(f"benchmark: {e}")
        return
    st = lab_pool._state(lab)
    todo = _pick(lab, st, names, model)
    if not todo and not lab.failures:
        lab.fail("benchmark: no node to measure")
    results = []
    for n, body in todo:
        had, prefs = lab_pool._loaded(n), n.get("load_prefs") or {}
        if had and prefs.get("name") != had:
            prefs = {"name": had}  # no saved settings for that model: the node's defaults
        hello = n.get("hello") or {}
        lab.say("info", f"benchmark: {n['name']} is {node_code(n)} in the results; {body['name']}, settings {settings_code(body)}")
        try:
            got = _measure(lab, n, body, runs, timeout)
            now = _get_state(lab)
            cur = lab_pool._find(now, n["name"]) or {}
            rec = {"v": bench_history.VERSION, "date": time.strftime("%Y-%m-%d", time.gmtime()), "outpost": agent_version(cur or n, now),
                   "llama": ((cur.get("hello") or hello).get("runtime") or {}).get("build") or "?", "cluster": cluster,
                   "node": node_code(n), "model": body["name"], "settings": settings_code(body),
                   "ctx": (cur.get("load_prefs") or {}).get("ctx") or 0, **got}
            slow = bench_history.compare(history, rec)
            if slow:
                lab.say("warn", f"{n['name']} looks slower ({'; '.join(map(bench_history.describe, slow))}); measuring again")
                rec.update(_better(got, _measure(lab, n, body, runs, timeout, warm=False)))
                slow = bench_history.compare(history, rec)
            results.append(rec)
            print(bench_history.LOG_MARK + bench_history.line(rec), flush=True)
            for s in slow:
                lab.fail(f"benchmark: {n['name']} with {body['name']} is slower: {bench_history.describe(s)}")
            if not slow:
                past = len(bench_history.series(history, rec))
                lab.say("ok", f"{n['name']}: no slower than before ({past} earlier results)" if past else
                        f"{n['name']}: first result of this node, model and settings; nothing to compare with yet")
        except Failed as e:
            lab.fail(f"benchmark: {n['name']}: {e}")
        finally:  # also when a round failed half way
            if had:
                lab_pool._reload(lab, n, prefs, n["name"], had)
            else:
                lab.call("POST", f"/api/nodes/{n['id']}/unload", {})
    if results:
        with open(os.environ.get("OUTPOST_LAB_BENCH_OUT") or "bench-results.jsonl", "w", encoding="utf-8") as f:
            f.writelines(bench_history.line(r) + "\n" for r in results)
        print("\n" + bench_history.trend([r for r in history if bench_history.key(r) in {bench_history.key(x) for x in results}] + results) + "\n")
