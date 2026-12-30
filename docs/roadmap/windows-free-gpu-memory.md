---
title: Free graphics memory on Windows is the lower of two readings
status: Built (this PR); not tried on a real node
size: S
manual: Needs a Windows machine with an NVIDIA card and another program on it: load a model that nearly fills the card, and look for "other programs hold" in the node log
---
llama.cpp issue 35752: on Windows with an NVIDIA card, `--list-devices` and llama.cpp's own fitting count memory that other programs hold as free. The reporter's model went from 62 to 3.5 tokens a second.

The node now takes the lower of that figure and `nvidia-smi`'s (`node_freevram_smi.go`): for the placing of a mixture-of-experts model (`freeVRAM`), and, with one NVIDIA card, for llama.cpp's fitting, whose margin (`--fit-target`) grows by the difference when it is 256 MB or more. A number of GPU layers or a fitting the owner chose, and pools, are left alone. When llama.cpp fixes its figure the difference is 0 and nothing changes.

Untested: real Windows. Left: with two or more NVIDIA cards the fitting margin stays as it was, because it counts for each card alike.
