---
title: Electricity use and cost estimate
status: Built (this PR); untested on real GPUs, real RAPL counters, Windows and Macs
size: M
release: 1.0
e2e: energy.py
---
Survey rank 12. Nodes add `power_w` to the heartbeat: NVIDIA `power.draw` from the nvidia-smi query already used for stats (`hw_nvidia.go`), amdgpu/Intel `hwmon` power (`hw_power.go`), and the CPU package from RAPL energy counters with wrap handling (Linux). The controller integrates watts times the gap since the last heartbeat (gaps over 30 s are not counted) into watt-hours per node per day (`energy.go`, saved to `energy.json` with the node history, 400 days). The Spending page (admin only) shows the month's kWh, a per-node table, the nodes that report no power, and an optional price per kWh (setting `power_price_kwh`, `POST /api/spending/power-price`, admin only) for a cost. Labelled an estimate and a floor (parts with sensors only, never wall power). Left out on purpose: per-task and per-answer kWh (no honest way to attribute a shared node's draw), Windows non-NVIDIA and Macs (no readable sensor). Untested: real sensors of any kind (the rig has none; unit tests cover parsing, RAPL wrap and the ledger).
