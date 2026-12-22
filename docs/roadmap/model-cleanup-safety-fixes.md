---
title: Models Clean up and file check safety fixes (line-by-line review, batch D)
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Unit tests cover it (model_use_test.go, node_cleanup_test.go, model_check_test.go, model_verify_test.go, chat_load_test.go); no rig or lab check deletes real model copies.
---
Fixes from the December line-by-line review to Models **Clean up** (`model_use.go`), the background file check (`model_check.go`) and the weekly store check (`model_verify.go`). The rule: Clean up never deletes a file that is in use or is the last copy the cluster can get.

- **MD-2, D2-2, D3-1:** embedding, speech, reranker and decision models are no longer listed by Clean up (they run in on-demand servers and never count as "loaded"); their jobs now record a Last used time; and a node refuses to delete the model of a running helper server or image server (`protectedModels` in `node_cleanup.go`), also while a helper server is starting.
- **MD-1:** in Local-only mode Clean up lists no controller copies, and a node's copy only when the controller stores the model, because Hugging Face cannot serve it again.
- **D3-4:** a node's copy is not listed while the model's network folder is offline.
- **MD-6:** when a node reports that it no longer holds a copy, that copy's use times are dropped, so a copy that comes back is new and not listed as unused.
- **MD-5, D3-3:** a model file that cannot be opened or read (network folder not mounted) is no longer saved as a permanent file warning; offline folders are skipped, the check runs again when the folder's scan finds it back (at most hourly), and reads from a network folder give up after two minutes.
- **MD-4:** the weekly store check looks at the library again before it reports a problem, so a model unstored, released, removed or downloaded again while it ran is not reported as damaged.
- **D2-4:** a chat request to load a model by name no longer finds the decision model in the catalog.

Left open: the Clean up dialog still starts with every listed box ticked (`web/model-cleanup.js`); **Free controller space** by hand is still allowed in Local-only mode; a really damaged stored copy stays "ready" although the banner says to use Retry.

The delete itself no longer trusts the list the browser holds: the dialog posts its picks to `POST /api/model-cleanup`, the controller works the preview out again and skips any copy that has left it since (`handleModelCleanupRun`, `TestCleanupRunChecksThePreviewAgain`), and the node looks at what is in use again before each folder it deletes.
