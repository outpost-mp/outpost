---
title: Dictation and audio files as transcripts
status: Built (this PR); untested on the real cluster
size: M
e2e: speech.py
manual: Real transcription quality, the Firefox microphone on a self-signed certificate, phones, Windows and macOS nodes need hand tests; the e2e rig uses a stub speech server.
---
Owner approved 2026-12-06 (feature survey item 16, steps 1 and 3; read aloud and live voice not approved). A microphone button in the chat box records in the browser; the controller sends the clip to a node running a small speech model (catalog entry Qwen3-ASR 0.6B Q8_0 with its audio projector, `ggml-org/Qwen3-ASR-0.6B-GGUF`) through llama-server's `input_audio` chat input, and the text lands at the cursor to edit before sending. The button only shows when a speech model is ready and a node that knows the new job kind is online (`speech_ready` in the state). Attaching an audio file gives its transcript as a text document, like YouTube captions.

Code: `cmd/outpost/speech.go` (WAV check, model and node choice, `POST /api/speech/transcribe`), `node_speech.go` (the `transcribe` job and the speech server, which is the embedding server manager started with `--mmproj` instead of `--embeddings`), `web/speech.js` (recording, 16 kHz WAV pieces of at most 30 s cut at the quietest moment, transcript chips). New node feature `job.transcribe` keeps the job away from older nodes. Speech models are kept out of chat, vision, task and load choices (`isAuxName`). Audio is held in memory only, on the browser, controller and node.

Untested: real transcription quality, real llama.cpp builds with Qwen3-ASR (the file names are from the Hugging Face listing, read through a cache), Firefox microphone on a self-signed certificate, phone browsers, Windows and macOS nodes. The 1.7B model is not in the catalog because its file names were not read.
