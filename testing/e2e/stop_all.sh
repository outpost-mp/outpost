#!/bin/sh
# Stops test processes by executable name, never by matching command text
# (which would also match the shell running this script).
# the rig also runs updated or rolled-back copies named outpost-<version> (update_rollback.py)
for p in $(pgrep -x "outpost(-[0-9.]+)?") $(pgrep -x llama-server); do kill "$p" 2>/dev/null; done
for p in $(pgrep -x python3); do
  if tr '\0' ' ' < /proc/$p/cmdline 2>/dev/null | grep -q "llama-fake/llama-server"; then kill "$p"; fi
done
sleep 1
