# The short crash drill (testing/crash_drill.py): the controller, a node or both are killed 40 times at random moments
# while many things change, and after each crash everything Outpost had confirmed must still be there. Then 25 power cuts
# (what was not flushed to disk is gone), where this runs on Linux as root or with a passwordless sudo. No browser.
#
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/crash.py
#
# It uses the rig's program and nothing else of the rig: its own controller, nodes, stubs, ports (18900 and up) and
# folder. About 5 minutes. A failure prints the seed and keeps the folder with the logs.
import os, subprocess, sys

E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
drill = os.path.dirname(os.path.dirname(os.path.abspath(__file__))) + "/crash_drill.py"
run = [sys.executable, drill, E + "outpost"]
code = subprocess.run(run + ["--crashes", "40"]).returncode
sudo = [] if hasattr(os, "geteuid") and os.geteuid() == 0 else ["sudo", "-n"]
if sys.platform == "linux" and os.path.exists("/dev/loop-control") and subprocess.run(sudo + ["true"], stderr=subprocess.DEVNULL).returncode == 0:
    code = subprocess.run(sudo + run + ["--power", "--crashes", "25", "--port", "18910"]).returncode or code
else:
    print("no power cuts: they need Linux, loop devices and root")
print("crash: " + ("ok" if code == 0 else "failed"))
sys.exit(code)
