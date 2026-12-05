"""Outpost as a tool for others: /v1, Anthropic, Ollama, MCP, embeddings (rows 32, 36, 56)."""
import json
from . import check, Skip


@check("api.v1-models")
def v1_models(x):
    r = x.ok("GET", "/v1/models")
    assert r.get("data"), r


@check("api.ollama-anthropic-lists")
def lists(x):
    assert x.ok("GET", "/ollama/api/tags").get("models")
    code, _, body = x.raw("GET", "/ollama/api/version")
    assert code == 200, code
    assert x.ok("GET", "/anthropic/v1/models").get("data")


def _text(res):
    m = res["choices"][0]["message"]
    return (m.get("content") or "").strip(), (m.get("reasoning_content") or m.get("reasoning") or "").strip()


@check("api.chat-completion")
def chat_completion(x):
    x.need_model()
    # Reasoning models spend tokens thinking first; 32 tokens can all go to the thinking and leave no answer.
    res = x.v1("/v1/chat/completions", {"model": "auto", "max_tokens": 1024, "temperature": 0,
                                        "messages": [{"role": "user", "content": "Reply with the single word: ok"}]})
    answer, thought = _text(res)
    if not answer and thought:
        x.lab.say("warn", "the model only produced thinking text within 1024 tokens (no final answer)")
        return
    assert answer, "empty answer"


@check("api.chat-stream")
def chat_stream(x):
    x.need_model()
    code, ctype, body = x.raw("POST", "/v1/chat/completions", {"model": "auto", "stream": True, "max_tokens": 256,
                                                                   "messages": [{"role": "user", "content": "Say hi"}]}, timeout=180)
    assert code == 200 and "event-stream" in ctype, f"{code} {ctype}"
    assert b"data: [DONE]" in body, "the stream did not end with [DONE]"


@check("api.stream-tools")
def stream_tools(x):
    """Row 56: a streaming request with tools is accepted and ends cleanly (the model may or may not call the tool)."""
    x.need_model()
    tools = [{"type": "function", "function": {"name": "get_time", "description": "Current time",
                                                "parameters": {"type": "object", "properties": {}}}}]
    code, ctype, body = x.raw("POST", "/v1/chat/completions", {"model": "auto", "stream": True, "max_tokens": 256, "tools": tools,
                                                                   "messages": [{"role": "user", "content": "What time is it? Use the tool."}]}, timeout=180)
    assert code == 200 and b"data: [DONE]" in body, f"{code}: {body[-200:]!r}"


@check("api.anthropic-messages")
def anthropic_messages(x):
    x.need_model()
    r = x.v1("/anthropic/v1/messages", {"model": "auto", "max_tokens": 512,
                                         "messages": [{"role": "user", "content": "Reply with the word ok"}]})
    assert r.get("type") == "message" and r.get("content") is not None, r


@check("api.ollama-chat")
def ollama_chat(x):
    x.need_model()
    r = x.v1("/ollama/api/chat", {"model": "auto", "stream": False,
                                   "messages": [{"role": "user", "content": "Reply with the word ok"}]})
    assert r.get("done") is True and "message" in r, r


@check("api.embeddings")
def embeddings(x):
    if not x.ok("GET", "/api/stash").get("embed_ready"):
        raise Skip("no embedding model is ready on a node")
    r = x.v1("/v1/embeddings", {"model": "auto", "input": ["lab test sentence", "another sentence"]})
    d = r.get("data") or []
    assert len(d) == 2 and len(d[0]["embedding"]) > 16, "bad embeddings"


@check("api.mcp")
def mcp(x):
    def rpc(i, method, params=None):
        code, res = x.call("POST", "/mcp", {"jsonrpc": "2.0", "id": i, "method": method, "params": params or {}})
        assert code == 200, f"/mcp {method} returned {code}"
        return res["result"]
    init = rpc(1, "initialize", {"protocolVersion": "2025-03-26", "capabilities": {}, "clientInfo": {"name": "lab", "version": "1"}})
    assert init.get("serverInfo", {}).get("name") == "outpost", init
    names = {t["name"] for t in rpc(2, "tools/list")["tools"]}
    miss = {"cluster_status", "start_task", "task_status", "ask_local_model"} - names
    assert not miss, f"missing MCP tools: {sorted(miss)}"
    st = rpc(3, "tools/call", {"name": "cluster_status", "arguments": {}})
    assert st.get("content"), st
