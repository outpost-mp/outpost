# The short damage drill (testing/damage_drill.py): every state file of a controller is damaged in turn, then every file of a
# node, and backups are damaged and restored onto fresh folders. One bad file must not stop the start, take anything else
# with it, or be lost without a notice. No browser.
#
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/damage.py
#
# It uses the rig's program and nothing else of the rig: its own controllers, nodes, stubs, ports (19100 and up) and folders.
# About 3 minutes. A failure prints the seed; run the drill by hand with --seed and --keep to look at the folder.
import os, shutil, subprocess, sys, tempfile

E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
drill = os.path.dirname(os.path.dirname(os.path.abspath(__file__))) + "/damage_drill.py"
tmp = tempfile.mkdtemp(prefix="outpost-damage-folder-")
bad = []
try:
    for part in ([], ["--node"], ["--backup"]):  # the first fills the folder, the others use it again
        if subprocess.run([sys.executable, drill, E + "outpost", "--quick", "--folder", tmp + "/filled", *part]).returncode:
            bad.append(" ".join(part) or "controller")
finally:
    shutil.rmtree(tmp, ignore_errors=True)
print("damage: " + ("failed: " + ", ".join(bad) if bad else "ok"))
sys.exit(1 if bad else 0)
