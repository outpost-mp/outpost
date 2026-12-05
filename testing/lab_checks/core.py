"""Read-only checks: controller pages, settings, placement, stats, catalog."""
from . import check, Skip


@check("core.healthz")
def healthz(x):
    r = x.ok("GET", "/healthz")
    assert r.get("ok") is True, r


@check("core.tls")
def tls(x):
    r = x.admin("GET", "/api/tls")
    assert len(r.get("fingerprint", "")) == 64 and r.get("expires"), r


@check("core.install-pages")
def install_pages(x):
    for path, needle in (("/install.sh", b"outpost"), ("/install.ps1", b"outpost"), ("/licenses", b"")):
        code, _, body = x.raw("GET", path)
        assert code == 200 and needle in body.lower(), f"{path} returned {code}"


@check("core.web-ui")
def web_ui(x):
    import re
    code, _, body = x.raw("GET", "/")
    assert code == 200 and b"<script" in body, f"/ returned {code}"
    srcs = re.findall(rb'<script[^>]+src="([^"]+)"', body)
    assert len(srcs) >= 10, f"only {len(srcs)} script tags in the page"
    for s in srcs:
        s = s.decode()
        if s.startswith("http"):
            continue
        code, _, _ = x.raw("GET", "/" + s.lstrip("/"))
        assert code == 200, f"{s} returned {code}"


@check("core.me")
def me(x):
    r = x.ok("GET", "/api/me")
    assert r.get("role") in ("admin", "user") and "prefs" in r, r


@check("core.sessions-audit")
def sessions_audit(x):
    s = x.admin("GET", "/api/sessions")
    assert isinstance(s, list) and s, "no sessions listed"
    a = x.admin("GET", "/api/audit")
    assert isinstance(a, list) and a, "the audit log is empty or unreadable"


@check("core.settings")
def settings(x):
    r = x.ok("GET", "/api/settings")
    for k in ("agent_mode", "best_of_n", "llama_repo_default", "llama_build"):
        assert k in r, f"settings lack {k}"


@check("core.config-export")
def config_export(x):
    r = x.admin("GET", "/api/config/export")
    assert r.get("format") == 1 and "settings" in r, list(r)


@check("core.storage")
def storage(x):
    r = x.ok("GET", "/api/storage")
    assert r.get("total", 0) > 0 and "parts" in r, r


@check("core.spending")
def spending(x):
    r = x.ok("GET", "/api/spending")
    assert "total" in r and r.get("days"), list(r)


@check("core.placement")
def placement(x):
    r = x.ok("GET", "/api/placement")
    assert r.get("mode") in ("auto", "manual", "off") or r.get("mode"), r
    assert isinstance(r.get("roles"), list), r
    # a node told to run its best pick on CPU although it has a GPU is a finding, not a failure
    for role in r["roles"]:
        for n in role.get("nodes") or []:
            if n.get("warn"):
                x.lab.say("warn", f"placement {role.get('role')}: {n.get('name')}: {n['warn']}")


@check("core.best-all-preview")
def best_all(x):
    x.ok("GET", "/api/placement/best-all")


@check("core.node-history")
def node_history(x):
    online = x.online()
    for rng in ("1h", "24h", "7d"):
        r = x.ok("GET", f"/api/node-history?range={rng}")
        assert isinstance(r.get("nodes"), dict), f"{rng}: {list(r)}"
    r = x.ok("GET", "/api/node-history?range=1h")
    if online:
        have = [n for n in online if r["nodes"].get(n.get("id"))]
        assert have, "no online node has stats points in the last hour"


@check("core.scorecard")
def scorecard(x):
    x.ok("GET", "/api/scorecard")


@check("core.catalog")
def catalog(x):
    r = x.ok("GET", "/api/models")
    text = str(r).lower()
    miss = [w for w in ("deepseek", "nemotron", "qwen3-embedding", "nomic") if w not in text]
    assert not miss, "model catalog lacks: " + ", ".join(miss)


@check("core.images-models")
def images_models(x):
    r = x.ok("GET", "/api/images/models")
    assert r.get("models"), r


@check("core.stash-list")
def stash_list(x):
    r = x.ok("GET", "/api/stash")
    assert "embed_model" in r, list(r)


@check("core.lists")
def lists(x):
    for p in ("/api/projects", "/api/chats", "/api/tasks", "/api/templates", "/api/groups",
              "/api/notifications", "/api/memory", "/api/search?q=lab"):
        x.ok("GET", p)


@check("core.node-details")
def node_details(x):
    """Per node: hello info present, hardware reported, logs readable (rows 39, 42, 55a use these)."""
    nodes = x.online()
    if not nodes:
        raise Skip("no node online")
    for n in nodes:
        h = n.get("hello") or {}
        assert h.get("agent_version"), f"{n.get('name')}: no agent version"
        assert h.get("ram_bytes") or h.get("ram_gb") or h.get("cpu_model") or h.get("cpus"), f"{n.get('name')}: no hardware in hello"
        code, _ = x.call("GET", f"/api/nodes/{n['id']}/logs")
        assert code == 200, f"{n.get('name')}: logs returned {code}"
