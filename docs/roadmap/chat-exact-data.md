---
title: Chat produces exact data with a program
status: Built (this PR); untested with real local models
size: S
manual: The change is prompt wording and a refusal pattern; offline tests cover the text and the pattern, but whether a real local model writes and runs the program needs a lab chat probe.
---
Mark asked chat for an EDID hex block and the local model answered that it "can't generate an EDID hex string from scratch". Run code was off, so it had no tool, and the Run code offer card only matched "I can't run code". Now the chat base prompt (`chat_prompt.go`) says exact data (hex or binary, checksums, hashes, encodings, exact arithmetic, conversions) is never refused: use a code tool when offered, otherwise give the short Python program and say it needs Run code. The run_code tool text and `chatRunSystem` (`chat_tools.go`, `chat_run.go`) name those uses and tell the model to compute, print hex, write binary to `out/` and check it before answering. `exactDataRefusal` in `setting_offers.go` makes "can't generate/compute ... hex, checksum, hash, EDID, from scratch" bring up the **Turn on Run code** card. Tests: `exact_data_test.go`. Untested: real local models; lab prompt baselines do not use the chat base prompt, so none change.
