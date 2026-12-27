package main

import (
	"context"
	"testing"
	"time"
)

// Stop pressed for a command that has just ended, while its report still waits for its turn after a lost connection: the
// node threw the report away. The controller never heard that the job is over, showed it as running for its whole time
// limit and ten minutes more, and kept one of the node's places taken for that long.
func TestStopDoesNotLoseAResultThatWaits(t *testing.T) {
	n, got := listeningNode(t)
	n.jobs = map[string]context.CancelFunc{}
	n.mail.welcomed(true) // connected again; what waits has not been sent yet (openMail)
	_ = n.send("job.output", JobOutput{JobID: "j", Data: "a long output"})
	_ = n.send("job.result", JobResult{JobID: "j", Status: "succeeded"})
	n.cancelJob("j")
	n.openMail(n.conn, true, 0)
	for {
		select {
		case env := <-got:
			switch env.Type {
			case "job.output":
				t.Error("the output of a stopped job was sent all the same")
			case "job.result":
				return
			case "node.mail_sent":
				t.Fatal("everything that waited was sent, and the job's end was not in it")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the node sent nothing")
		}
	}
}
