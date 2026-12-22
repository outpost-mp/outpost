---
title: A model that crashes rarely comes back every time
status: Built (this PR); untested with a real llama-server crash
size: S
manual: Needs a server that crashes several times over hours; unit tests kill a stand-in llama-server and backdate when it became ready; the memory-lending server only shares the tested rule.
---
llama-server was started again at most 3 times per load, however far apart the crashes were, so a model that crashed once a week
stayed down after the fourth. Now a server that worked for 30 minutes (`crashForget`, `node_llama.go`) starts with a clean count;
one that keeps crashing sooner still stops after 3 tries and is reported. The memory-lending server (5 tries, `node_rpc.go`) follows the
same rule. vLLM is not started again after a crash, as before.
