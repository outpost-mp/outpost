---
title: Standing speed benchmark
status: Built (PR 764); two real runs on a one-node CPU test cluster (2026-12-22), GPU nodes not yet measured
size: M
stages: benchmark
e2e: labbench.py
---
A lab stage, `benchmark` (`testing/lab_bench.py`), measures per node how long a model load takes, the wait for the first word (after a load, and after a prompt of about 2,600 tokens) and the reading and writing speed, with the method of the 2026-12-21 speed study. Results are lines in `testing/bench/history.jsonl` (`testing/bench_history.py` adds, checks and shows them). Every run compares itself with that history and fails when a node got slower, after measuring it a second time. How to run it and read the trend: `docs/BENCHMARK.md`.

Node names stay out of the committed file: a node is a code made from its id, processor and graphics cards, so changed hardware starts a new series.

It is started by hand, like the other stages that change a cluster. The runner has no write access to the repository, so a result is committed by a person or a pull request.

Also fixed: the lab stages that put a node's own model back (`lab_pool.load_body`) dropped its extra llama-server arguments and its split across GPUs.

First real runs (2026-12-22, second lab cluster, one CPU node, a 0.5B model): two runs, back to back, took 2 minutes each and gave the same figures to within 0.03%, single rounds differed by about 2%, so the limits for "slower" are well above the noise of an idle node. How much results differ from day to day is not known yet.

Untested: GPU nodes, Windows and macOS nodes, a thinking model that ignores the request not to think.
