---
title: December 2026 model catalog refresh
status: Built (this PR); downloads and loads untested on the real cluster
size: S
manual: Catalog entries only; the repositories, file names, sizes and licences were checked against the Hugging Face API on 2026-12-21, but no download or load was run.
---
Adds ten entries to the built-in catalog (`modelCatalog` in `controller_models.go`): Qwen4 35B-A3B (UD-IQ2_M and UD-Q4_K_M), Nemotron Cascade-3 30B-A3B (Q4_K_M, a community quantization by mradermacher because NVIDIA publishes no GGUF), NemoChonk Nano 95B-A7B Preview (UD-IQ3_XXS and UD-Q4_K_XL), Inkling 2 Mini (UD-Q4_K_M and UD-Q8_K_XL), GLM 5.3 Flash (UD-IQ1_S and UD-IQ4_XS) and GLM 5.3 (UD-IQ1_S). Vision models carry their `mmproj-F16.gguf`. Not added: NemoChonk Flash 422B (no GGUF repository found), and other quant levels (Unsloth hosts them all; the catalog's "other file" download picks them by hand). Untested: that the current llama.cpp builds load the new architectures (Qwen4, Nemotron-H, Inkling 2, GLM 5.3).
