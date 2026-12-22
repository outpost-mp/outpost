#!/bin/sh
# Stops the rig's processes: outpost (also the outpost-<version> copies update_rollback.py leaves) and the fake
# llama-server, by executable name (never by matching command text alone, which would also match the shell running this
# script) and only those that work in this rig's folder, so an Outpost installed on the same machine is left alone.
RUN=$(cd "$(dirname "$0")" && pwd)/run
rig() {
  for p in $(pgrep -x "outpost(-[0-9.]+)?") $(pgrep -x llama-server) $(pgrep "^python"); do
    a=$(tr '\0' ' ' < /proc/$p/cmdline 2>/dev/null) || continue
    case "$a" in
    *python*" $RUN/"*"/llama-fake/llama-server "*) echo "$p" ;;
    *python*) ;; # the browser scripts and the stub Claude
    *" $RUN/"*) echo "$p" ;;
    esac
  done
}
for p in $(rig); do kill "$p" 2>/dev/null; done
i=0
while [ -n "$(rig)" ]; do
  i=$((i + 1))
  # 10 s to end cleanly; a process a failed drill left frozen never does
  if [ $i -ge 20 ]; then for p in $(rig); do kill -9 "$p" 2>/dev/null; done; sleep 1; break; fi
  sleep 0.5
done
exit 0
