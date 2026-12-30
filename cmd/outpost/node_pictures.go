package main

// A model whose picture part does not load: llama-server ends, although the model itself would run. Muse Glimmer 1.5
// does this on a llama.cpp from before it could read that model's pictures. The node then loads the model without the
// projector, says so, and reports it (Heartbeat.NoPictures), so no message with a picture is sent to it.

import (
	"errors"
	"fmt"
	"strings"
)

// mmprojFailed is what llama-server writes when the projector, and nothing before it, stops it (server-context.cpp).
const mmprojFailed = "failed to load multimodal model"

// picturesFailed says why the projector of this load did not load, or "" when the failure is not its. A speech model is
// nothing without its projector, so it fails as before.
func (l *llamaMgr) picturesFailed(ml ModelLoad, err error) string {
	if err == nil || ml.MMProj == "" || isSpeechName(ml.Name) || errors.Is(err, errSuperseded) || !strings.HasPrefix(err.Error(), serverStoppedLoading) {
		return ""
	}
	l.mu.Lock()
	tail := l.logTail
	l.mu.Unlock()
	if tail == nil {
		return ""
	}
	return pictureFailure(tail.String())
}

// pictureFailure finds the projector's failure in llama-server's last lines and gives the reason it wrote.
func pictureFailure(log string) string {
	lines := strings.Split(log, "\n")
	failed := -1
	for i, line := range lines {
		if strings.Contains(line, mmprojFailed) {
			failed = i
		}
	}
	if failed < 0 {
		return ""
	}
	// The line before it that says what was wrong, such as "unknown projector type: muse-glimmer-1.5".
	for i := failed - 1; i >= 0 && i >= failed-8; i-- {
		for _, mark := range []string{"unknown projector type", "error:", "failed to", "unable to"} {
			if at := strings.Index(strings.ToLower(lines[i]), mark); at >= 0 {
				return clip(strings.TrimSpace(lines[i][at:]), 160)
			}
		}
	}
	return "llama.cpp did not say why"
}

func noPicturesNote(build, why string) string {
	return fmt.Sprintf("This model runs without pictures: its picture part did not load on this node's llama.cpp %s (%s). A newer llama.cpp may read it.", build, strings.TrimSuffix(why, "."))
}

// notePictures and picturesKnownBad remember, until this program restarts, which llama.cpp could not read a model's
// projector.
func (l *llamaMgr) notePictures(model, build, why string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.noPics == nil {
		l.noPics = map[string]string{}
	}
	l.noPics[model+"\x00"+build] = why
}

func (l *llamaMgr) picturesKnownBad(model, build string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.noPics[model+"\x00"+build]
}
