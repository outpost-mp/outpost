---
title: A taken port no longer stops the picture, vLLM, embedding or pooling server
status: Built (this PR); untested on the real cluster
size: S
manual: It needs another program to take a port within moments of Outpost choosing it; unit tests replay that (`node_port_test.go`)
---
Outpost picks a free port for each server it starts on a node, and another program could take that port before the server opened it. The chat model's server already recovers ([port-and-pause-races](port-and-pause-races.md)). Now the others do too: the picture server, vLLM, the pooling (memory lending) server, and the small servers for embeddings, speech, reranking and decisions. Each is started again with another port, three ports at most, and then the error names the reason.

- **vLLM:** a taken port is no longer held against a newly installed version. Before, the node could go back to the version before it and delete the new one.
- **Another program that says it is ready.** For vLLM and the small servers, a program on the port that answers requests without a key is not taken for Outpost's own server.

**Found and left:** the picture server loads its model before it opens its port, so a retry there costs a second load. If the program on its port also answers "ready" to everything, the picture still fails, and the next one works.
