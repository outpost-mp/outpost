---
title: Check of each stable release, and drills for a commit by hand
status: Built (this PR); both tried on GitHub from a branch
size: S
manual: Workflows on GitHub (.github/workflows/release-check.yml and drills.yml); they test releases and builds, not a feature.
---
**Release check** runs after `Build binaries`: signature, checksums and version of all five published programs, and a list of the product changes that are still only on `dev`. Release 1.6.2 went out without two security fixes because a waiting change under `.github/` held the promotion back, and nothing said so. The list never turns the run red, since something always waits; a broken release does, and `notify-failure.yml` then opens an issue.

**Drill round** runs the crash, power cut, random action and upgrade drills for one commit side by side, for a release that goes out by hand. It has no secrets and leaves no build cache behind.

Not covered: the Windows and macOS programs are not run, only read. Whether a waiting change matters is for a person to say: the words security, harden, sandbox and the like in its message only put it on top.
