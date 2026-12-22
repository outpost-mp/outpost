# Speed benchmark

A repeatable measurement of how fast your nodes are, kept over time, so that an Outpost or llama.cpp version that made
something slower shows up. It is a stage of the lab checks (`testing/LAB.md`): it runs against a real cluster, from your
own Gitea runner or from any computer with Python 3. The results are in `testing/bench/history.jsonl`.

## What it measures
On one node after another it unloads the model, loads it, sends a very short chat and then a prompt of about 2,600 tokens.
It does that once untimed and then three times, and keeps the middle value of each figure:

| Figure | Meaning |
| --- | --- |
| `load_s` | Seconds from asking for the load until the node is ready. The model file is already on the node, and mostly in its disk cache, so this is not the time of a first load after a restart. Read about four times a second. |
| `first_chat_s` | Seconds to the first word of the first short chat after a load. |
| `ttft_s` | Seconds to the first word after the long prompt. |
| `prompt_tps` | Prompt tokens read per second: the long prompt divided by `ttft_s`. A little lower than llama.cpp's own figure, because it includes the way there and back. |
| `gen_tps` | Answer tokens written per second, up to 128 of them. |

The two first-word times seem to move in steps of about 0.1 s, and the load time in steps of 0.25 s, so small changes do not show on
a very small model.

Each prompt starts with a new random code, so nothing comes from the prompt cache.

## Run it
**This loads and unloads models**: run it when nobody uses the cluster, since other work also makes the figures worse. Each
node gets its own model back afterwards with the settings it had. It is refused on a scheduled run.

In Gitea: **Actions → Lab → Run workflow**, `stages` = `benchmark`, and
- `cluster`: `lab2` for a second test cluster if you have one, else `main`,
- `bench_nodes`: node names, comma-separated; empty = every online node with a model loaded,
- `bench_model`: a library model to load with Outpost's default settings; empty = the model each node has loaded, with that
  node's own settings. Naming one is better for a trend: it stays the same when you change what a node normally runs, and it
  shows what Outpost's automatic settings do. It must be on the node's disk already.

By hand:
```sh
OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... OUTPOST_LAB_FINGERPRINT=... \
OUTPOST_LAB_STAGES=benchmark OUTPOST_LAB_BENCH_NODES=mynode OUTPOST_LAB_BENCH_MODEL=mymodel python3 testing/lab_smoke.py
```
The other variables are at the top of `testing/lab_bench.py`. A 0.5B model took 2 minutes; a big one on a slow
node can take half an hour (estimated). A node is left out, with the reason, when it is busy, paused, in a memory pool or runs vLLM, and
when another online node has the same model loaded (the answer could come from that one).

## Save the result
The run cannot write to the repository by itself. It prints one `BENCH {...}` line per node and writes the same lines to
`bench-results.jsonl`. Save that file, or the whole log, then:
```sh
python3 testing/bench_history.py add bench-results.jsonl
```
and commit `testing/bench/history.jsonl`. Adding the same result twice does nothing. The file is public, so a node is in it
under a code such as `cpu-1a2b3c`; the run's log says which node that is. `gpu-` only means that the node has a
graphics card: a model can still run on its processor. `outpost` is the version the node itself ran.

## Read the trend
`python3 testing/bench_history.py trend` prints a table per series, newest last, with the change against the line before. A
series is one cluster, node, model and set of load settings. Changing a node's processor or graphics card starts a new
series, and so does changing its load settings; a new llama.cpp or Outpost version does not, because that is what the
benchmark watches. **Changing only a node's memory is not noticed.**

Every run compares itself with the committed history and **fails when a node got slower**:

| Figure | Counts as slower |
| --- | --- |
| `load_s` | over 30% and at least 1.5 s |
| `first_chat_s` | over 40% and at least 0.5 s |
| `ttft_s` | over 20% and at least 0.3 s |
| `prompt_tps` | over 20% |
| `gen_tps` | over 15% |

It compares with the middle of the last five results (a sudden drop) and of the first five (many small drops that add up).
A node that looks slower is measured a second time, and only counts when it is slower both times. These limits are
estimates: two runs back to back on an idle node agreed to within 0.03%, but there is no long history yet; adjust them in `METRICS` in
`testing/bench_history.py` if they cry wolf.

When a slowdown is real: the `outpost` and `llama` columns say which of the two changed. When it is accepted (a
deliberate trade, for example), add the result with `--new-baseline "why"`, and later runs compare from there on.
