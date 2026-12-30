---
title: A model server that fails every request is started again
status: Built (this PR); not tried on a real node
size: S
manual: A real server cannot be made to fail like this on purpose; TestServerThatFailsEveryRequestIsStartedAgain and TestServerThatFailsOneRequestIsLeftAlone replay it
---
From llama.cpp issue 36077: a llama-server that lost its graphics card stays up, its health check is fine and every answer is a 500. Outpost already restarted it for the words "Compute error." (second-read-node). Two gaps were left: Vulkan's own words for a lost card come as "decode() failed: ...", and any other 500 that never ends was held against the request, so tasks used up their attempts on that node.

- "decode() failed: ..." now counts like "Compute error.", also for the embedding, re-ranking and decision servers.
- Any other 500 counts once the same one came twice in a row with no answer in between. Then the node asks its small test question, and restarts the server when that fails with the same words. The first failure is not tested, because the question costs the chat its prompt cache in that slot. Errors that are about the request (context size, an answer that could not be read) never count.
- The error the controller gets is `inference_unavailable`, which it already treats as the node's fault: cool-down, and the work goes to another node. So the controller needed no change; counting every 500 as the node's fault there would let a request that fails everywhere go round for ever.
- Pooled models, vLLM and attached servers are left alone, as before.

Code: `afterServerError`, `failsAgain` in `node_watchdog.go`.
