"""Tier tasks: real project tasks on the cluster's own models, graded by hidden checks (testing/task_grade).

Makes tasks in the standing test account (live_users.py), so the owner gets no notifications, and deletes them again. Each
takes minutes on the loaded models, about 30 of them several hours, so the tier is hand-started and works in parts:
OUTPOST_LAB_TIERS=tasks OUTPOST_LAB_ROWS=project-task-grades. OUTPOST_LAB_TASKS (comma-separated ids) limits the run to those
tasks, OUTPOST_LAB_TASK_PLANNER names the node that plans (default: Auto), OUTPOST_LAB_TASK_PARALLEL tasks run side by side
(default 3; they share the nodes, so minutes per task compare only between runs with the same number), and no task is started
after OUTPOST_LAB_TASK_MINUTES (default 90, so the last ones end within a runner's usual 3 hours); what was left out is printed as the list for the next part. Every result is written
to OUTPOST_LAB_TASK_GRADES (default task-grades.jsonl) as it comes in; read it with testing/grade_tasks.py report.
The scores are figures to compare, not a pass mark: the check fails only when a task could not be scored, and not when that is
because no node has the tools it needs.
"""
import json
import os
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor

from . import check, Skip

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "task_grade"))
import runner  # noqa: E402
import tasks as taskset  # noqa: E402


@check("tasks.grade", "tasks")
def grade(x):
    from .live_users import as_user
    from .live_util import need_exec, need_live
    x.need_real_model()
    need_exec(x)
    todo = taskset.load([t.strip() for t in os.environ.get("OUTPOST_LAB_TASKS", "").split(",") if t.strip()])
    planner = os.environ.get("OUTPOST_LAB_TASK_PLANNER", "").strip() or "auto"
    if planner != "auto":
        hit = [n for n in runner.nodes(x.state).values() if n["name"] == planner]
        if not hit:
            raise AssertionError(f"OUTPOST_LAB_TASK_PLANNER: no node is called {planner}")
        planner = "node:" + hit[0]["id"]
    need_live(x)  # tasks and chats load no model during the run
    r = runner.Runner(as_user(x), x, x.lab.say, planner, minutes=75)
    r.sweep()
    x.later(r.sweep, "delete the graded tasks")
    end = time.time() + 60 * float(os.environ.get("OUTPOST_LAB_TASK_MINUTES", "") or 90)
    recs, left, lock = [], [], threading.Lock()

    def one(t):
        if time.time() > end:
            left.append(t.id)
            return
        rec = r.run(t)
        with lock:
            recs.append(rec)
            with open(os.environ.get("OUTPOST_LAB_TASK_GRADES", "task-grades.jsonl"), "a", encoding="utf-8") as f:
                f.write(json.dumps(rec) + "\n")
            x.lab.say("info", runner.line(rec))
    with ThreadPoolExecutor(int(os.environ.get("OUTPOST_LAB_TASK_PARALLEL", "") or 3)) as pool:
        list(pool.map(one, todo))
    for s in runner.summary(recs):
        x.lab.say("info", s)
    if left:
        x.lab.say("info", "out of time; for the next part: OUTPOST_LAB_TASKS=" + ",".join(left))
    if recs and all(q["class"] == "not scored" for q in recs):
        raise Skip("no task could be scored: " + recs[0]["why"])
    lost = [f"{q['task']} ({q['why'][:80]})" for q in recs if q["class"] == "not scored" and not q.get("no_tool")]
    assert not lost, "not scored: " + "; ".join(lost)
