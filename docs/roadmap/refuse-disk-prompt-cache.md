---
title: llama-server's disk prompt cache is refused
status: Built (this PR); not tried on a real node
size: S
manual: A unit test covers it (TestLlamaArgumentsThatRecordPromptsAreRefused); there is nothing to see on a cluster but the refusal
---
New llama.cpp builds have `--cache-disk` (`-cdisk`), which saves the prompts that drop out of the RAM cache in a directory, unencrypted, and keeps them after a restart. A node keeps no readable job data, so a model with that extra argument is refused like one with `--log-prompts-dir` (`llamaTellingArgs`, `node_quiet.go`), in all its spellings. So are `--lookup-cache-dynamic` (`-lcd`), which saves the token sequences of what was read and written, and `--kv-offload-dir`, which keeps the chats' caches in an unencrypted file (llama.cpp deletes its name at once, but the data is on the disk while the model runs). Outpost's own encrypted chat caches (`node_kvcache.go`) are not affected. A model saved with the argument does not load until it is removed; the message names it.
