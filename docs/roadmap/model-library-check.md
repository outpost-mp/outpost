---
title: Fill the model library and check every model
status: Built; checked on a real cluster with 11 small models
size: M
release: 1.6
e2e: modellibrary.py
---
`testing/model_library.py` takes a list of models, downloads them into the network model folder a few at a time and checks each one
on an idle node with fixed questions for its type, then removes the node's copy and loads the node's own model back. Results are kept
after every model, so it can be stopped and started again. It uses no Claude.

`POST /api/models/{name}/try` (admin, `cmd/outpost/model_try.go`) asks one speech, reranker, decision or embedding model by name on one
node. Outpost otherwise picks these itself, so a new one could not be tried while a listed one was in the library.

Picture and video models are kept in the network folder too: each is put on a node, makes one file, and is removed again; the files
are saved for a person to look at. A license that must be accepted is never accepted by the script. Untested: real picture models on nodes,
and models over 20 GB on graphics cards.
The first 11 models on a real cluster (9 worked, 2 answered too much wrong) led to a separate result, "weak", for a model that runs but
is not good enough, a speed for every chat model, and picture questions for every model that has a picture file.
Lists in `testing/`: `model_library_all.json` (161 models, 5.3 TB), then `_more` and `_later` for a library of about 30 TB. Hugging Face limits
how much an account or address downloads in 30 days, so a big list needs a token in Outpost and more than one month.
Follow-up idea: a "Check this model" button on the Models page that does the same for one model.
