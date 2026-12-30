---
title: Choose a type for added models; show licenses in the catalog
status: Built (this PR); untested on the real cluster
size: S
manual: Add a speech, reranker, decision or embedding model whose name does not say so, pick its type, and use it for that job on a real node.
---
A model that is not in the catalog was typed by words in its name alone, so an embedding, reranker, speech or decision
model with an unhelpful name counted as a chat model. A person can now pick the type when adding it (Hugging Face, web
address, upload) or later from the library row's menu; the guess from the name stays the default. Every catalog entry
names its license, on its row under Suggested and in the library row's menu.
