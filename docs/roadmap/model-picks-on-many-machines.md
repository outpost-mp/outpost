---
title: Model picks and memory estimates checked on many kinds of machine
status: Built (this PR); held by tests with real model headers, untested on the real cluster
size: M
manual: Unit tests hold the table of machines (machine_picks_test.go); a real check is to press Pick best on a node, load the pick and compare its memory and speed
---
Pick best and the fit badges were checked on 44 made-up machines (boards, old desktops, laptops, Macs, NVIDIA and AMD cards from 2 to 32 GB, several cards, big servers), with the real headers of all 44 llama.cpp models in the catalog, against what llama.cpp b13636 allocates for each of them at up to four context sizes, six real server processes and six timed models.

**Wrong, now fixed**
- **Big models in several files were taken for dense.** Only the first file's header was read, and it often lists no weights. Qwen3.5 122B, Qwen4 and GLM 5.3 looked ten times too slow, and nodes did not keep their experts in RAM. Every part is read now (`gguf.ReadShapeParts`).
- **So was every model with a weight format Outpost did not know**, such as gpt-oss (MXFP4). Unknown formats are now sized from where the next tensor starts, so the next new format does not do it again.
- **Lookup tables counted as GPU memory and as read for every token.** Gemma 4 E4B was said to need 6.7 GB of a card and takes about 3.5 with its vision part. Qwen4 has 11 GB of them, read from disk.
- **Context cache:** gpt-oss was counted twice over; Gemma 4, Inkling 2, Qwen4, NemoChonk and DeepSeek V4.1 follow their own rules now.
- **Speeds on a CPU were 25 to 60% too low.** Dense models with an output layer of their own were also charged the mixture-of-experts penalty.
- **Split models:** the estimate now counts the experts that fit on the card.
- **The ranking:** a 2B model beat useful ones on slow machines, a split model beat one of nearly the same size that fits the card, 1-bit builds beat better 4-bit ones, a 2 GB board got no pick, and Qwen3.6 27B went before its successor (it is still in the catalog, no longer suggested).

The Models page, the Load dialog, Largest that fits, the advice on what to buy and the chat's speed tool use the same figures. Headers saved by older versions are read again once at the first start.

**Kept on purpose:** GLM 5.3 and DeepSeek V4.1 caches are estimated too high (their compression is not in the header), and estimates leave out up to 170 MB of state in hybrid models, which the 600 MB allowance covers. Pick best never suggests a pool.

**Tests:** `machine_picks_test.go` holds the pick for every machine, that more memory never gives a worse pick, and the memory and speeds measured. When the catalog changes, update `testdata/model_shapes.json` and the table.

**Untested:** real graphics cards (only a software one here), real Macs, Windows, the real cluster.
