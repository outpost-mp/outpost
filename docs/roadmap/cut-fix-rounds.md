---
title: A cut-off fix round does not end the fixing
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Needs a real model that reasons past its length limit; cut_room_test.go covers the rules with a stand-in
---
On the real cluster fix rounds by a node's model (4,096 tokens a step) were cut off while it reasoned in the answer
itself, with no tool call. The cut answer counted as finished, and a round with no changed file stopped the fixing.
Now a cut step that called no tool is asked, at most twice, to do the change in smaller steps (`agent.go`), a cut
tool call says it was cut, and a node's round that still changed nothing for lack of room or time goes on to the next
round (`tasks_fix.go`). Any task call whose answer was cut after much separate thinking is asked again without
thinking (`withRoomForAnswer` in `chat_limits.go`). The 4,096 limit itself is unchanged: in the run that was read it
was all rambling, and a higher one would have used up more of the round's 20 minutes.
