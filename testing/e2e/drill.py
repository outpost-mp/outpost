# The short cluster drill (testing/cluster_drill.py): long random lists of whole-cluster actions (loads, chats, tasks
# with models of their own, pauses, restarts, removed nodes, deleted chats and projects, controller restarts) on a
# controller and three nodes of its own, and after each list the rules that must always hold: what the controller
# says is loaded is what runs, nothing stays busy without work behind it, deleted things do no more work, a
# person's model stays, every request has an answer or a clear error, no slot or loan is left behind. No browser.
#
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/drill.py
#
# It uses the rig's program and nothing else of the rig: its own controller, nodes, stubs, ports (18560 and 18561)
# and folder (testing/drill-run/). Two lists of 60 actions with seeds from the clock, so every night tries something
# new; DRILL_SEED, DRILL_RUNS and DRILL_STEPS change that. About 10 minutes. A failure prints the seed and how to
# play the list again and cut it down, and keeps the logs.
import os, subprocess, sys, time

E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
drill = os.path.dirname(os.path.dirname(os.path.abspath(__file__))) + "/cluster_drill.py"
seed = os.environ.get("DRILL_SEED") or str(int(time.time()) % 1000000)
code = subprocess.run([sys.executable, drill, "--bin", E + "outpost", "--seed", seed, "--go-on",
                       "--runs", os.environ.get("DRILL_RUNS", "2"), "--steps", os.environ.get("DRILL_STEPS", "60")]).returncode
print("drill: " + ("ok" if code == 0 else "failed"))
sys.exit(code)
