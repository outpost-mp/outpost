# Decision-model probe

Survey idea 13 (December 2026): can a small decision model make Outpost's routing choices (which
project thread a message belongs to, which kind of model a chat needs, 3D or chat, review or change)
better or faster than today's rules and prompts?

llama.cpp's own server answers decision models at `POST /v1/systemone` (Nemotron 3.5 Decision since
build b13209, Liquid d1, and others; see the server README). This probe needs nothing from Outpost:

```sh
llama-server -m NVIDIA-Nemotron-3.5-Decision-8B-Q4_K_M.gguf --port 9931 -c 4096 -b 4096 -ub 4096 &
python3 testing/decision_probe/probe.py systemone http://127.0.0.1:9931 --label nemotron-8b
# baseline: the same questions to an ordinary chat model (OpenAI-style /v1)
python3 testing/decision_probe/probe.py chat https://192.0.2.10:8443/v1 qwen3-coder-30b --token $OUTPOST_LAB_TOKEN
```

`cases.json` holds the hand-labelled cases; `PROBE_CASES=hard.json` runs the harder project-chat routing set (14 threads, terse messages, replies that need the latest news). A bidirectional decision model reads the whole prompt in one batch, so start the server with `-b 4096 -ub 4096 -c 4096` or long questions are refused. Results go to `results-<label>.json` (git-ignored).

`followups.json` holds 79 messages in a project with one thread: 35 follow-ups that name it only indirectly ("that review should cover the LICENSE file as well") and 44 that must not go to it, each with Nemotron's answer. `followups.py` asks a server again; `TestFollowUpNumbers` holds Outpost's rule to the recorded answers.

## Real project chats

`livechats.py` asks a running controller instead: it makes one throwaway project with six threads, sends 14 labelled messages through the real project chat on one node's loaded chat model, prints where each one ended up, and deletes the project again. Run it once without a decision model in the library and once with it:

```sh
OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=... python3 testing/decision_probe/livechats.py NODE_ID before
```

It takes 10 to 15 minutes and writes `live-<label>.json` (git-ignored). The routing model's own picks are in the controller's log (`routing model: chat <id> -> ...`). It cancels each task as soon as it starts, which may make the chat model bring that task up again.
