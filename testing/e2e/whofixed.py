"""Who made and fixed a finished task, for the scripts that run one to the end."""

async def check_fixer(pg, tid, whole_task):
    """whole_task: Claude was picked for everything, so it also fixes the tests; else a node takes over once the plan is approved and nothing more is paid."""
    t = await pg.evaluate("(id) => fetch('/api/tasks/' + id).then(r => r.json())", tid)
    log = [e["text"] for e in t["events"]]
    paid = [e["text"] for e in t["events"] if e["level"] == "cost" and e["text"].startswith("Fix round")]
    assert t["test_status"] == "passed", (t["test_status"], log)
    assert any(x.startswith("Fix round 1 changed: wordcount/core.py") for x in log), f"no fix round repaired core.py: {log}"
    if whole_task:
        assert t["planner"] == "claude" and paid, f"Claude was picked for the whole task, but did not do the fixes: {t['planner']} {log}"
    else:
        assert t["planner"].startswith("node:") and "Claude" in (t.get("planned_by") or "") and not paid, f"a node should take over after Claude's plan: {t['planner']} {log}"
