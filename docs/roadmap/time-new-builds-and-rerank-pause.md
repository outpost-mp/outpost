---
title: Time the graphics card at each llama.cpp build, shorter re-ranking pause
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests cover both (TestNewBuildTimesTheCardAgain, TestRerankPauseAfterASlowSearch). By hand, after a llama.cpp update, load a model from the Models page on a node with a graphics card. The load shows "checking GPU speed" once, and the node's details show the new speeds
---
Two things the [second read of the node code](second-read-node.md) found and left as a choice.

- **Graphics card.** The speed check took the figures of an older llama.cpp build of the same kind as those of the new one, so a
  build that is much slower or faster on a card was never noticed. Each new build is timed at its first ordinary load, about a
  minute. A load that a chat waits for uses the older figures, and so does a build that cannot be timed. One failed run does not count
  against the card: it is tried again a day later. The last two builds are remembered, for a node that goes back and forth.
- **Re-ranking.** One slow search paused re-ranking for 10 minutes, but the model leaves the node's memory after 5 idle minutes,
  so a node that is slow to load it never got to use it. The pause is now 2 minutes. A second slow search in a row, or a real
  failure, still pauses it for 10.
