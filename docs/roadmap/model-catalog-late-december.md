---
title: Muse Glimmer 1.5 and other late December 2026 models
status: Built (this PR); downloads and loads untested on the real cluster
size: S
manual: Catalog entries only; the repositories, file names, sizes and GGUF headers were read from Hugging Face on 2026-12-30, but no model was downloaded in full or loaded.
---
Adds eleven entries to the built-in catalog (`modelCatalog` in `controller_models.go`): Muse Glimmer 1.5 30B (UD-IQ3_XXS, Meta's INT4 Q4_K, Q8_0), Flint 1.1 40B (Q4_K_M, Q8_0), Hy4.1 Flash (IQ2_M, IQ4_NL), NemoChonk Flash 422B Preview (Q2_K) and DeepSeek V4.1 Flash 1214 (UD-IQ1_S, UD-Q2_K_XL, UD-IQ3_XXS). The DeepSeek 1017 entries are kept but hidden from suggestions, since 1214 replaces those weights. The 1214 entries are not marked as needing a special build: llama.cpp's main branch now knows the architecture.

The Muse Q8, Flint Q8, Hy4.1 and NemoChonk Flash entries are not coding-flagged, so Pick best never chooses them by itself until someone has tried them.

Not added: Amazon Ergo (the smallest GGUF is over 600 GB), GLM 5.4 (llama.cpp's main branch does not list its architecture), MedGemma 2, Cohere Transcribe 2.0 and Clef-2 (a medical, a speech and a decision model, each of which would need its own prompt or routing work checked first).

Untested: that the node's llama.cpp build loads Muse Glimmer (and reads images with it), Flint, Hy4.1 and NemoChonk Flash.
