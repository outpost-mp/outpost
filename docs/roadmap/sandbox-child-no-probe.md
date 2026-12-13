---
title: Sandbox child starts no helper process; stuck sandbox tests fail fast
status: Built (this PR); the CI hang it follows was not reproduced
size: S
manual: A reliability fix inside the sandbox child and its unit tests (internal/sandbox/linux_test.go); nothing user-visible to check on the cluster.
---
The CI race job once hung for 25 minutes in `TestSandboxStrictNetworkOff`: a sandboxed command never exited and the test waited with no limit. The hang did not come back in about 150,000 stress runs on the CI runner (31,000 of them with the race detector), so its cause is not known. Two things changed. The sandbox child (`applyLandlock` in `internal/sandbox/linux.go`) used to run the node's whole capability probe, which started and waited for a second helper process inside every sandboxed command; it now asks the kernel for the Landlock version with one system call (`landlockABI`). The node's own probe gives up after 10 seconds (`probeLimit`) instead of waiting forever. In the tests, a sandboxed command that is still running after a minute is killed and the test fails with a list of the stuck processes and what each thread is waiting in (`procGroupDump`), so a repeat names its cause. Node jobs were never at risk of waiting forever: they run under the job's own time limit.
