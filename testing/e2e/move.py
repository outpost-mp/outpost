# The move drill (testing/move_drill.py): a controller with accounts, a chat, a project, three nodes and a memory pool is
# restored from a backup, copied, put on another address, taken back in time and started twice, and its certificate is
# replaced and left to expire with nodes online and offline. No browser.
#
#   OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/move.py
#
# It uses the rig's program and nothing else of the rig: its own controllers, nodes, ports (19300 and up, on 127.0.0.1 to
# 127.0.0.3) and folders. About 6 minutes, Linux. After a failure run the drill by hand with --only CASE and --keep to look
# at the folders and logs.
import os, subprocess, sys

E = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
drill = os.path.dirname(os.path.dirname(os.path.abspath(__file__))) + "/move_drill.py"
sys.exit(subprocess.run([sys.executable, drill, E + "outpost"]).returncode)
