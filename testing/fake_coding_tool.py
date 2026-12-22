#!/usr/bin/env python3
"""Stands in for Claude Code, Codex and opencode when `outpost launch` is tested (testing/lab_checks/dec21.py, e2e/launch.py).

`outpost launch claude` starts whatever program called "claude" is first on PATH. install(dir) writes three small wrappers
there that run this file. It reads its settings only from where the real tool reads them (the command line, the
environment), trusts only the certificates the real tool would trust, and makes one real call to the controller:
  - without --local: the MCP tool list_models, or the one in FAKE_TOOL_CALL ({"name": ..., "arguments": {...}});
  - with --local: one short model call through the API that tool uses (Anthropic messages, Responses, chat completions).
What it saw goes to the file in FAKE_TOOL_OUT as JSON, never the token itself. It exits with FAKE_TOOL_EXIT (default 0).
It says nothing about how the real tools behave beyond the settings they document."""
import json
import os
import re
import ssl
import sys
import urllib.error
import urllib.request

PROMPT = "Reply with the single word: ok"


def install(folder):
    for tool in ("claude", "codex", "opencode"):
        p = os.path.join(folder, tool)
        with open(p, "w") as f:
            f.write(f'#!/bin/sh\nexec "{sys.executable}" "{os.path.abspath(__file__)}" {tool} "$@"\n')
        os.chmod(p, 0o755)


def tls(tool):
    """The roots the real tool would use: Node adds NODE_EXTRA_CA_CERTS to its own, Codex uses CODEX_CA_CERTIFICATE alone."""
    env = os.environ
    if tool == "codex" and env.get("CODEX_CA_CERTIFICATE"):
        ctx = ssl.create_default_context(cafile=env["CODEX_CA_CERTIFICATE"])
    else:
        ctx = ssl.create_default_context()
        if tool != "codex" and env.get("NODE_EXTRA_CA_CERTS"):
            ctx.load_verify_locations(env["NODE_EXTRA_CA_CERTS"])
    # Python 3.13 turns these two on; neither Node nor Codex does, and the first refuses certificates they accept.
    for flag in ("VERIFY_X509_STRICT", "VERIFY_X509_PARTIAL_CHAIN"):
        ctx.verify_flags &= ~getattr(ssl, flag, 0)
    return ctx


def expand(s):
    """${VAR} (Claude Code) and {env:VAR} (opencode) in a setting."""
    return re.sub(r"\$\{(\w+)\}|\{env:(\w+)\}", lambda m: os.environ.get(m.group(1) or m.group(2), ""), s)


def codex_settings(argv):
    """Codex's -c key=value settings; the values are TOML strings or numbers, which JSON reads too."""
    out = {}
    for i, a in enumerate(argv[:-1]):
        if a == "-c":
            k, _, v = argv[i + 1].partition("=")
            out[k] = json.loads(v)
    return out


def plan(tool, argv):
    """(kind, url, token, model): where this tool would send its first request."""
    env = os.environ
    if tool == "claude":
        if env.get("ANTHROPIC_BASE_URL"):
            assert "ANTHROPIC_API_KEY" not in env, "ANTHROPIC_API_KEY would win over the cluster's token"
            return "anthropic", env["ANTHROPIC_BASE_URL"] + "/v1/messages", env["ANTHROPIC_AUTH_TOKEN"], env["ANTHROPIC_MODEL"]
        s = json.loads(argv[argv.index("--mcp-config") + 1])["mcpServers"]["outpost"]
        return "mcp", s["url"], expand(s["headers"]["Authorization"]).removeprefix("Bearer "), ""
    if tool == "codex":
        s = codex_settings(argv)
        if s.get("model_provider"):
            p = f"model_providers.{s['model_provider']}."
            assert s[p + "wire_api"] == "responses", s
            return "responses", s[p + "base_url"] + "/responses", env[s[p + "env_key"]], s["model"]
        return "mcp", s["mcp_servers.outpost.url"], env[s["mcp_servers.outpost.bearer_token_env_var"]], ""
    cfg = json.loads(env["OPENCODE_CONFIG_CONTENT"])
    if cfg.get("model"):
        prov, _, model = cfg["model"].partition("/")
        o = cfg["provider"][prov]["options"]
        assert model in cfg["provider"][prov]["models"], cfg
        return "chat", o["baseURL"] + "/chat/completions", expand(o["apiKey"]), model
    s = cfg["mcp"]["outpost"]
    return "mcp", s["url"], expand(s["headers"]["Authorization"]).removeprefix("Bearer "), ""


def request_body(kind, model):
    if kind == "mcp":
        call = json.loads(os.environ.get("FAKE_TOOL_CALL") or '{"name": "list_models", "arguments": {}}')
        return {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": call}
    msgs = [{"role": "user", "content": PROMPT}]
    if kind == "responses":
        return {"model": model, "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": PROMPT}]}],
                "stream": True, "store": False, "max_output_tokens": 1024}
    return {"model": model, "messages": msgs, "max_tokens": 1024}


def main():
    tool, argv = sys.argv[1], sys.argv[2:]
    out = {"tool": tool, "args": argv, "ok": False}
    try:
        kind, url, token, model = plan(tool, argv)
        out.update(kind=kind, url=url, model=model, token_on_command_line=bool(token) and any(token in a for a in argv),
                   token_vars=sorted(k for k in os.environ if re.fullmatch(r"OUTPOST_(\w+_)?TOKEN", k)))
        req = urllib.request.Request(url, json.dumps(request_body(kind, model)).encode(), {
            "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Authorization": "Bearer " + token})
        with urllib.request.urlopen(req, timeout=300, context=tls(tool)) as r:
            out["reply"] = r.read().decode("utf-8", "replace")
        out["ok"] = True
    except urllib.error.HTTPError as e:
        out["error"] = f"HTTP {e.code}: {e.read().decode('utf-8', 'replace')[:300]}"
    except Exception as e:
        out["error"] = f"{type(e).__name__}: {e}"
    with open(os.environ["FAKE_TOOL_OUT"], "w") as f:
        json.dump(out, f)
    sys.exit(int(os.environ.get("FAKE_TOOL_EXIT") or 0))


if __name__ == "__main__":
    main()
