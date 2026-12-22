"""Lab stage "pool": memory pooling across two real nodes, through the controller API.

This stage CHANGES the cluster: it turns memory pooling on, loads a model on one node (the main
node) with a second node (the helper) lending its memory, and unloads both nodes' own models while
it runs. It runs only when OUTPOST_LAB_STAGES contains "pool"; the Gitea workflow offers it only on a
manual "Run workflow", and lab_smoke.py refuses it on a scheduled run.

When main and helper are both on a version whose peer server carries pooling streams (hello.peer.stream),
the controller pools over pinned TLS through the helper's model-transfer port and no RPC port opens.
Otherwise it uses the plain pool port with a source-IP gatekeeper (llama.cpp's RPC protocol has no
authentication or encryption of its own: plain pools are for trusted LANs only). Both paths are checked.

Environment:
  OUTPOST_LAB_POOL_MAIN    name of the main node (required)
  OUTPOST_LAB_POOL_HELPER  name of the helper node (required)
  OUTPOST_LAB_POOL_MODEL   library model to load pooled (required, must be "ready" in the library).
                           Ideally one that fits main + helper together but not main alone.
  OUTPOST_LAB_POOL_TIMEOUT seconds the pooled load may take (default 1800: weights go over the LAN)

Steps, following /testing/README.md "Lab checks" and the pooling test plan:
  1. while pooling is off (if it is), a pooled load is refused
  2. pooling is switched on
  3. the model is loaded on main with the helper lending: the helper reports an address it lends on,
     and main finishes a NEW load of the model (its load operation turns ready after the request; the
     pool listing alone is not enough, since the controller records the pool as soon as it is asked
     and main may already be running the same model unpooled)
  4. from the runner (not the main node), nobody else can use the helper:
     TLS: a stream with a wrong token is closed without "OK", and the plain pool port is not open;
     plain: a connection to the helper's RPC port is closed at once by the gatekeeper
  5. one short chat answer from the pooled model, then a longer answer for generation speed (tok/s)
  5b. the helper's Outpost is restarted in the middle of the pool (OUTPOST_LAB_POOL_RESTART=0 skips this): the
     controller puts the pool back by itself and the pooled model answers again
  6. pooling is switched off again: main unloads, the helper stops lending, a plain pool's port closes
Afterwards the pooling setting is put back as it was and each node's own model (if it had one)
is loaded again with its last load settings, even when a step failed.
"""
import os
import socket
import ssl
import time

POLL = float(os.environ.get("OUTPOST_LAB_POLL", "5"))
STREAM_PROTO = "outpost-rpc/1"  # transfer.StreamProto
PLAIN_POOL_PORT = 50052  # the plain path's first choice (node_rpc.go)


def _state(lab):
    code, st = lab.call("GET", "/api/state")
    return st if code == 200 and isinstance(st, dict) else {}


def _find(st, name):
    for n in st.get("nodes") or []:
        if (n.get("name") or "").lower() == name.lower():
            return n
    return None


def _loaded(n):
    hb = (n or {}).get("heartbeat") or {}
    return hb.get("loaded_model") or ((n or {}).get("hello") or {}).get("loaded_model") or ""


def _wait(lab, what, test, timeout):
    start = time.time()
    while time.time() - start < timeout:
        st = _state(lab)
        got = test(st)
        if got == "error":
            return None
        if got:
            lab.say("ok", f"{what} after {int(time.time() - start)} s")
            return got
        time.sleep(POLL)
    lab.fail(f"{what}: not seen within {timeout} s")
    return None


def _hostport(ep):
    if not ep or ":" not in ep:
        return None, None
    host, port = ep.rsplit(":", 1)
    return host.strip("[]"), int(port) if port.isdigit() else None


def _gatekeeper(lab, host, port):
    """The helper must close a connection from anywhere but the main node."""
    try:
        s = socket.create_connection((host, port), timeout=8)
    except ConnectionRefusedError:
        lab.say("ok", f"helper RPC port {port} refuses the runner outright")
        return
    except OSError as e:
        lab.say("warn", f"helper RPC port {port} not reachable from the runner ({e}); gatekeeper not tested")
        return
    s.settimeout(5)
    try:
        data = s.recv(16)
        if data == b"":
            lab.say("ok", f"helper gatekeeper closed the runner's connection to port {port}")
        else:
            lab.fail(f"helper RPC port {port} answered the runner with data: the allow-list let it in")
    except socket.timeout:
        lab.fail(f"helper RPC port {port} kept the runner's connection open: the allow-list let it in")
    except OSError:
        lab.say("ok", f"helper gatekeeper reset the runner's connection to port {port}")
    finally:
        s.close()


def _peer(n):
    return ((n or {}).get("hello") or {}).get("peer") or {}


def _tls_capable(n):
    p = _peer(n)
    return bool(p.get("stream") and p.get("fingerprint") and p.get("port"))


def _op(st, node_id):
    return ((st.get("ops") or {}).get(node_id)) or {}


def _stream_gate(lab, host, port):
    """A TLS pool: a stream that presents a wrong token must be closed without "OK"."""
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE  # a negative test: what matters is that the helper refuses us
    ctx.set_alpn_protocols([STREAM_PROTO])
    try:
        raw = socket.create_connection((host, port), timeout=8)
    except OSError as e:
        lab.say("warn", f"helper peer port {port} not reachable from the runner ({e}); token check not tested")
        return
    try:
        s = ctx.wrap_socket(raw, server_hostname=host)
    except (OSError, ssl.SSLError) as e:
        raw.close()
        lab.say("warn", f"TLS to the helper's peer port {port} failed ({e}); token check not tested")
        return
    try:
        if s.selected_alpn_protocol() != STREAM_PROTO:
            lab.fail(f"helper peer port {port} does not offer pooling streams ({STREAM_PROTO})")
            return
        s.settimeout(12)  # the server gives a token 10 s
        s.sendall(b"lab-check-wrong-token\n")
        try:
            data = s.recv(16)
        except socket.timeout:
            lab.fail(f"helper peer port {port} kept a wrong-token stream open")
            return
        except (OSError, ssl.SSLError):
            data = b""
        if data.startswith(b"OK"):
            lab.fail(f"helper peer port {port} accepted a stream with a wrong token")
        else:
            lab.say("ok", f"helper refused a pooling stream with a wrong token on port {port}")
    finally:
        s.close()


def _gen_speed(lab, model):
    """Generation speed of the pooled model on a longer answer (information, not pass/fail)."""
    t0 = time.time()
    code, res = lab.call("POST", "/v1/chat/completions", {
        "model": model, "max_tokens": 200, "temperature": 0,
        "messages": [{"role": "user", "content": "Count from 1 to 100 in words, separated by commas."}]},
        timeout=900)
    dt = time.time() - t0
    if code != 200 or not isinstance(res, dict):
        lab.say("warn", f"speed run returned {code}; no tok/s figure")
        return
    tm = res.get("timings") or {}  # the controller's figures from llama-server (openai_state.go v1Timings)
    toks = tm.get("completion_tokens") or (res.get("usage") or {}).get("completion_tokens") or 0
    gen = tm.get("tokens_per_second")
    if gen:
        lab.say("info", f"pooled generation: {gen:.1f} tok/s over {toks} tokens; wall time {dt:.1f} s")
    elif toks and dt > 0:
        lab.say("info", f"pooled generation: about {toks / dt:.1f} tok/s ({toks} tokens in {dt:.1f} s, "
                        f"including the prompt)")
    else:
        lab.say("warn", "speed run gave no token count; no tok/s figure")


def _port_closed(host, port):
    try:
        with socket.create_connection((host, port), timeout=5):
            return False
    except OSError:
        return True


def _helper_restart(lab, main, helper, model, timeout):
    """Step 5b: the helper's Outpost is restarted in the middle of the pool. The controller must put the pool back by
    itself: the helper lends again, main loads the model again (a new load operation) and answers. The danger this
    looks for is main left without a model, or serving on without the helper."""
    op_before = _op(_state(lab), main["id"]).get("updated")
    code, res = lab.call("POST", f"/api/nodes/{helper['id']}/restart", {})
    if code != 200:
        lab.fail(f"restarting {helper['name']} returned {code}: {(res or {}).get('error', res)}")
        return

    # No wait for "the helper stopped lending" here: a restart is over in a few seconds (4 s on the lab on
    # 2026-12-20), which a 5 second poll misses, and the step then waited 180 s for something that had already
    # happened. The check below needs a new load on main after the restart, which proves the pool was rebuilt.
    started = time.time()

    def back(st):
        m, h = _find(st, main["name"]), _find(st, helper["name"])
        hb, op = (m or {}).get("heartbeat") or {}, _op(st, main["id"])
        if op.get("updated") != op_before and op.get("op") == "model.load" and op.get("state") == "failed":
            lab.fail(f"{main['name']}: the load after the helper's restart failed: {op.get('error') or 'no detail'}")
            return "error"
        if _loaded(m) == model and hb.get("inference_ready") and op.get("updated") != op_before \
                and helper["name"] in (m.get("pool_names") or []) and (h or {}).get("lending_to") == main["name"] \
                and ((h or {}).get("heartbeat") or {}).get("rpc_endpoint"):
            return h
        return None
    if not _wait(lab, f"pool back after {helper['name']} restarted ({main['name']} serving {model} with it lending)", back, timeout):
        m = _find(_state(lab), main["name"])
        lab.say("info", f"  {main['name']} now: loaded {_loaded(m) or 'nothing'}, pool {(m or {}).get('pool_names') or []}")
        return
    code, res = lab.call("POST", "/v1/chat/completions", {
        "model": model, "max_tokens": 32, "temperature": 0,
        "messages": [{"role": "user", "content": "Reply with the single word: ok"}]}, timeout=600)
    try:
        text = res["choices"][0]["message"]["content"].strip() if code == 200 else ""
    except (KeyError, IndexError, TypeError, AttributeError):
        text = ""
    if text:
        lab.say("ok", f"pooled model answered {text[:40]!r} after the helper's restart; the pool was back in {int(time.time() - started)} s")
    else:
        lab.fail(f"chat after the helper's restart returned {code}: {str(res)[:200]}")


def _set_pooling(lab, on):
    code, res = lab.call("POST", "/api/settings", {"pooling_enabled": on})
    if code != 200:
        lab.fail(f"turning pooling {'on' if on else 'off'} returned {code}: {res}")
        return False
    return True


def load_body(prefs):
    """The load request that repeats a node's saved load settings (load_prefs in /api/state)."""
    body = {k: prefs.get(k) for k in ("name", "ctx", "gpu_layers", "threads", "cache_type", "flash_attn", "draft",
                                      "parallel", "cpu_moe", "split_mode") if prefs.get(k)}
    if prefs.get("extra_args"):  # saved as a list, asked for as one line
        body["extra_args"] = " ".join(prefs["extra_args"])
    return body


def _reload(lab, n, prefs, label, had):
    if not had:
        return
    if not prefs or not prefs.get("name"):
        lab.say("warn", f"{label}: had {had} loaded but no saved load settings; load it again by hand")
        return
    code, res = lab.call("POST", f"/api/nodes/{n['id']}/load", load_body(prefs))
    if code != 200:
        lab.fail(f"{label}: could not load its own model {prefs['name']} again ({code}: {res})")
        return
    def serving(st):
        hb = (_find(st, n["name"]) or {}).get("heartbeat") or {}
        if hb.get("llama_error"):
            lab.fail(f"{label}: own model {prefs['name']} failed to start: {hb['llama_error'][:300]}")
            return "error"
        return _loaded(_find(st, n["name"])) == prefs["name"] and hb.get("inference_ready")

    # Loaded in the heartbeat is not enough (it shows before llama-server is up, and
    # a failed start comes later): it must be ready, and still ready 20 s on.
    if not _wait(lab, f"{label}: own model {prefs['name']} ready again", serving, 600):
        return
    time.sleep(20)
    if serving(_state(lab)):
        lab.say("ok", f"{label}: own model {prefs['name']} still ready after 20 s")
    else:
        lab.fail(f"{label}: own model {prefs['name']} stopped being ready within 20 s of loading")


def run(lab, st):
    main_name = os.environ.get("OUTPOST_LAB_POOL_MAIN", "").strip()
    helper_name = os.environ.get("OUTPOST_LAB_POOL_HELPER", "").strip()
    model = os.environ.get("OUTPOST_LAB_POOL_MODEL", "").strip()
    timeout = int(os.environ.get("OUTPOST_LAB_POOL_TIMEOUT", "1800") or 1800)
    if not (main_name and helper_name and model):
        lab.fail("stage pool needs OUTPOST_LAB_POOL_MAIN, OUTPOST_LAB_POOL_HELPER and OUTPOST_LAB_POOL_MODEL")
        return
    st = _state(lab)
    main, helper = _find(st, main_name), _find(st, helper_name)
    for label, n in (("main", main), ("helper", helper)):
        if not n:
            lab.fail(f"{label} node not found")
            return
        if not n.get("online") or n.get("running_jobs"):
            lab.fail(f"{n['name']}: offline or busy; pick idle online nodes")
            return
        if n.get("lending_to") or n.get("pool_names"):
            lab.fail(f"{n['name']}: already in a pool; dissolve it first")
            return
    others = [n["name"] for n in (st or {}).get("nodes") or [] if n.get("lending_to") or n.get("pool_names")]
    if others:  # the clean-up switches pooling off, which would dissolve these too
        lab.fail(f"already in a pool: {', '.join(others)}; this stage would dissolve it, so end it first")
        return
    code, lib = lab.call("GET", "/api/models")
    rec = next((m for m in ((lib or {}).get("models") or []) if m.get("name") == model), None)
    if not rec or rec.get("status") != "ready":
        lab.fail(f"model '{model}' is not ready in the library")
        return
    code, settings = lab.call("GET", "/api/settings")
    was_on = bool((settings or {}).get("pooling_enabled"))
    before = {
        "main": (main, main.get("load_prefs"), _loaded(main)),
        "helper": (helper, helper.get("load_prefs"), _loaded(helper)),
    }
    gb = (rec.get("bytes_total") or 0) / 2**30
    lab.say("info", f"pool: {model} ({gb:.1f} GiB) on {main['name']} with {helper['name']} lending; "
                    f"pooling was {'on' if was_on else 'off'}; own models: "
                    f"{_loaded(main) or 'none'} / {_loaded(helper) or 'none'}")
    tls = _tls_capable(main) and _tls_capable(helper)
    lab.say("info", "pool path: " + ("pinned TLS through the peer port (both nodes support streams)" if tls else
                                     "plain pool port with the IP gatekeeper (a node lacks stream support)"))
    ep_host = ep_port = None
    plain_port = None  # a plain pool's RPC port, checked closed after the pool ends
    try:
        if not was_on:
            code, res = lab.call("POST", f"/api/nodes/{main['id']}/load", {"name": model, "pool": [helper["id"]]})
            if code == 409:
                lab.say("ok", "pooled load refused while pooling is off")
            else:
                lab.fail(f"pooled load while pooling is off returned {code}, expected 409")
                return
            if not _set_pooling(lab, True):
                return
        # The controller lists the pool (pool_names, lending_to) as soon as it accepts the request, and
        # main may already be serving this very model on its own, so those fields prove nothing. Only a
        # model.load operation for this model that turned ready after the request does.
        op_before = _op(_state(lab), main["id"]).get("updated")
        code, res = lab.call("POST", f"/api/nodes/{main['id']}/load", {"name": model, "pool": [helper["id"]]})
        if code != 200:
            lab.fail(f"pooled load returned {code}: {(res or {}).get('error', res)}")
            return
        started = time.time()

        def ready(st):
            m, h = _find(st, main["name"]), _find(st, helper["name"])
            hb = (m or {}).get("heartbeat") or {}
            op = _op(st, main["id"])
            fresh = op.get("updated") != op_before
            # Only the load's own failure ends the wait: the pipeline reports helper and runtime trouble
            # as a failed model.load too (controller_models_nodeops.go), and a runtime step may retry.
            if fresh and op.get("op") == "model.load" and op.get("target") == model and op.get("state") == "failed":
                lab.fail(f"{main['name']}: pooled load failed: {op.get('error') or 'no detail'}")
                return "error"
            if fresh and hb.get("llama_error") and op.get("op") == "model.load":
                lab.fail(f"{main['name']}: {hb.get('llama_error')}")
                return "error"
            if not (fresh and op.get("op") == "model.load" and op.get("target") == model
                    and op.get("state") in ("ready", "done")):
                return None
            if _loaded(m) == model and hb.get("inference_ready") and helper["name"] in (m.get("pool_names") or []) \
                    and (h or {}).get("lending_to") == main["name"] \
                    and ((h or {}).get("heartbeat") or {}).get("rpc_endpoint"):
                return h
            return None

        h = _wait(lab, f"{main['name']} serving {model} pooled with {helper['name']}", ready, timeout)
        if not h:
            return
        load_s = int(time.time() - started)
        ep_host, ep_port = _hostport((h.get("heartbeat") or {}).get("rpc_endpoint"))
        peer_port = _peer(h).get("port")
        if not ep_port:
            lab.fail(f"{helper['name']} is lending but reports no address")
        elif tls and ep_port == peer_port:
            lab.say("ok", f"{helper['name']} lends memory through its peer port {ep_port} over TLS")
            _stream_gate(lab, ep_host, ep_port)
            if _port_closed(ep_host, PLAIN_POOL_PORT):
                lab.say("ok", f"no plain pool port open on {helper['name']} (port {PLAIN_POOL_PORT} closed)")
            else:
                lab.fail(f"{helper['name']} has the plain pool port {PLAIN_POOL_PORT} open during a TLS pool")
        elif tls:
            lab.fail(f"both nodes support TLS pooling but {helper['name']} lends on port {ep_port}, "
                     f"not its peer port {peer_port}: the pool fell back to the plain path")
            plain_port = ep_port
            _gatekeeper(lab, ep_host, ep_port)
        else:
            lab.say("ok", f"{helper['name']} lends memory on plain port {ep_port}")
            plain_port = ep_port
            _gatekeeper(lab, ep_host, ep_port)
        t0 = time.time()
        code, res = lab.call("POST", "/v1/chat/completions", {
            "model": model, "max_tokens": 32, "temperature": 0,
            "messages": [{"role": "user", "content": "Reply with the single word: ok"}]}, timeout=600)
        if code == 200:
            try:
                text = res["choices"][0]["message"]["content"].strip()
            except (KeyError, IndexError, TypeError, AttributeError):
                text = ""
            dt = time.time() - t0
            if text:
                lab.say("ok", f"pooled model answered {text[:40]!r} in {dt:.1f} s; load took {load_s} s")
                _gen_speed(lab, model)
            else:
                lab.fail("pooled model answered with empty text")
        else:
            lab.fail(f"chat with the pooled model returned {code}: {res}")
        if code == 200 and os.environ.get("OUTPOST_LAB_POOL_RESTART", "1") != "0":
            _helper_restart(lab, main, helper, model, timeout)
    finally:
        # Step 6 and the clean-up: switching pooling off dissolves every pool.
        if _set_pooling(lab, False):
            _wait(lab, "pool dissolved (main unloaded, helper stopped lending)",
                  lambda st: (not (_find(st, helper["name"]) or {}).get("lending_to")
                              and not ((_find(st, helper["name"]) or {}).get("heartbeat") or {}).get("rpc_endpoint")
                              and _loaded(_find(st, main["name"])) != model) or None, 180)
            if plain_port:  # a TLS pool's peer port stays open: it also serves model transfers
                time.sleep(3)
                if _port_closed(ep_host, plain_port):
                    lab.say("ok", f"helper RPC port {plain_port} closed")
                else:
                    lab.fail(f"helper RPC port {plain_port} still open after the pool ended")
        if was_on:
            _set_pooling(lab, True)
        lab.say("info", f"pooling setting put back to {'on' if was_on else 'off'}")
        for label in ("main", "helper"):
            n, prefs, had = before[label]
            if not prefs or prefs.get("name") != had:
                prefs = {"name": had}  # no saved settings for that model: the node's defaults
            _reload(lab, n, prefs, n["name"], had)
