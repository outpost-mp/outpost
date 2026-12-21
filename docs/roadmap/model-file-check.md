---
title: Check model files in the background
status: Built; untested on the real cluster
size: S
manual: Unit tests (internal/gguf/check_test.go, cmd/outpost/model_check_test.go) cover the checks; the badge only shows for an odd file, which no lab model has.
---
Survey 2026-12b idea 9. Once a model is ready, `model_check.go` reads its files' headers in the background (two at a time) and keeps warnings on the model (`check` in its record): a GGUF header that cannot be read, a file shorter than its tensor table says, a model with no architecture, and chat templates (GGUF `tokenizer.chat_template*`, or a folder model's `tokenizer_config.json`, `chat_template.json`, `chat_template.jinja`) that contain a web address, Python internals (`__class__`, `__globals__`, `os.system`...), invisible characters, blunt orders to the model, or are over 64 KB (`internal/gguf/check.go`). Never blocks: the model is usable before and after. Models page shows a **File warning** fold next to the name. Direct models read the header (or template files) from Hugging Face; models found on a node are not checked. A model is checked again when its files change or `gguf.CheckRules` goes up. Hugging Face's published SHA-256 was already compared during downloads (`hfWantSums`). Mark's ask (2026-12-21): users start using the model right away; checks only warn.
