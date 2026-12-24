# What long chats remember

Eight made-up conversations that grow past the model's context, and 96 questions about what was said early on: names, numbers, decisions, corrections ("no, use X instead"), a pasted file, and rules for the answers. The test lets a chat grow message by message as Outpost would, with its notes and excerpts (`cmd/outpost/chat_summary.go`), then asks each question and checks the answer with patterns.

It needs a real model on a llama-server; Outpost itself need not run. On a 4-core machine with Qwen3.5 4B one conversation takes about 10 minutes, and four at once about 25.

```sh
llama-server -m Qwen3.5-4B-Q4_K_M.gguf --port 18501 -c 32768 -np 4
OUTPOST_MEMORY_URL=http://127.0.0.1:18501 go test ./cmd/outpost -run TestChatMemoryGrade -v -timeout 5h
```

| Variable | Meaning |
| --- | --- |
| `OUTPOST_MEMORY_URL` | The model server. Without it only the files are checked, which is what CI does. |
| `OUTPOST_MEMORY_KEY`, `OUTPOST_MEMORY_MODEL` | Its key and the model's name, if it needs them. The name also picks the sampler settings. |
| `OUTPOST_MEMORY_SET` | Only files whose names start with this: `tune`, `held`, or one conversation. |
| `OUTPOST_MEMORY_RUNS`, `OUTPOST_MEMORY_FIRST` | Number of runs and the first seed. |
| `OUTPOST_MEMORY_FILL` | How many times the small talk between the facts is multiplied (1). |
| `OUTPOST_MEMORY_CTX` | Context of the pretended node (8192). |
| `OUTPOST_MEMORY_MODE` | `chat` as Outpost answers, `cut` with old messages just dropped, `full` with everything sent, which shows what the model could do at best. |
| `OUTPOST_MEMORY_LOG` | A file for every request for notes, every note and every answer, one JSON object a line. |

Chance moves a run by a few answers, so compare several runs before calling a change better. Change prompts by looking at the `tune-` conversations only, and judge the change by the `held-` and `fresh-` ones. A conversation whose misses you have looked at is no longer a fair judge: write a new one.

A conversation file has `U:` and `A:` messages, `fill N` for N exchanges from `filler.txt`, and then questions: `Q kind: text`, each with one or more `want:` patterns that must all match and `not:` patterns that must not. `TestChatMemoryFiles` checks that the conversation really says what is asked.
