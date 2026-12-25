---
title: Say why a model server died while loading, also when it printed nothing
status: Built (this PR); tested with stand-in servers, not on a processor without AVX2
size: S
manual: Unit tests end stand-ins of every engine without a word (`node_exittext_test.go`). By hand, load a model in a virtual machine whose processor type hides AVX2 and read the error
---
A model server that died without printing anything left only "llama-server stopped while loading: ". Every engine
(llama-server, the small servers for embeddings and speech, the picture server, vLLM and the memory-lending server) now
says how its program ended, what it printed last or that it printed nothing, and for an illegal instruction that the
processor is the likely cause and what to do. The text is made in one place, `exitText` in `node_child.go`.

The old hint about the processor told everyone that Outpost has a compatible build. Only Intel Macs have one, so other
machines now read about the virtual machine's processor type instead.

A load that Linux killed without output now says "signal: killed", which the controller counts as too little memory and
no longer as a fault of a new llama.cpp build.
