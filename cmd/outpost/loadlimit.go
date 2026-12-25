package main

// How long a model may take to load. A fixed limit is wrong at both ends: a 230 GB model on a disk that reads
// 100 MB/s needs 40 minutes and never got them, while the message said that the model was too big. The limit now
// follows the size of the files, on the node (startAndWait) and in the controller's own wait for the node's answer
// (loadWait). A server that shows no sign of work past the old fixed limit is still given up early, where that can
// be seen (loadProgress).

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// readyLimit is how long a model server may take to answer after it was started, whatever the model's size.
var readyLimit = 15 * time.Minute

const (
	// readyPerGiB comes on top for every GiB of the model's files: a disk that reads 50 MB/s.
	readyPerGiB = 20 * time.Second
	// readyPerGiBPooled is that for a pool: the helpers' share is read, sent over the network and stored there.
	readyPerGiBPooled = 40 * time.Second
	readyMax          = 6 * time.Hour
)

// readyStuck is how long a server past readyLimit may show no sign of work before it counts as stuck.
var readyStuck = 10 * time.Minute

// readyLately: a server that worked this recently when its time ran out was slow. One that has been still for longer
// may hang, and which of the two it was is not known.
const readyLately = time.Minute

// loadLimit is how long one start of a model server may take for files of this size.
func loadLimit(bytes int64, pooled bool) time.Duration {
	per := readyPerGiB
	if pooled {
		per = readyPerGiBPooled
	}
	gib := float64(max(bytes, 0)) / (1 << 30)
	if gib > float64(readyMax/per) { // also keeps the product below in range
		return max(readyMax, readyLimit)
	}
	return max(readyLimit, min(readyLimit+time.Duration(gib*float64(per)), readyMax))
}

// loadLimitOf is loadLimit for the files a load reads on this node: the model's and its draft model's.
func (n *Node) loadLimitOf(ml ModelLoad) time.Duration {
	b := dirBytes(filepath.Join(n.modelsDir(), ml.Name))
	if ml.Draft != "" {
		b += dirBytes(filepath.Join(n.modelsDir(), ml.Draft))
	}
	return loadLimit(b, ml.pooled())
}

// loadBytes is the size of the named models' files, from the library or else the catalog.
func (c *Controller) loadBytes(names ...string) (total int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range names {
		if m := c.models[name]; m != nil && len(m.Files) > 0 {
			for _, f := range m.Files {
				total += f.Bytes
			}
		} else if ce := catalogEntry(name); ce != nil {
			total += ce.Bytes
		}
	}
	return total
}

// loadWait is how long the controller waits for a node to say how a load ended. The node always says so itself, and
// a node that goes away ends the wait too, so this is only a backstop. It has room for the four starts a load may
// make when its server hangs with one setting after another. The speed checks of a first load of a big
// mixture-of-experts model start it more often, from files that are in memory by then.
func (c *Controller) loadWait(ml ModelLoad) time.Duration {
	names := []string{ml.Name}
	if ml.Draft != "" {
		names = append(names, ml.Draft)
	}
	return 4*loadLimit(c.loadBytes(names...), ml.pooled()) + 5*time.Minute
}

// chatLoadLimit is chatLoadTimeout with the extra time a big model gets.
func (c *Controller) chatLoadLimit(model string) time.Duration {
	return chatLoadTimeout + loadLimit(c.loadBytes(model), false) - readyLimit
}

// loadWatch notes when a loading server last did something.
type loadWatch struct {
	last  uint64
	moved time.Time
	seen  bool // the server's work can be measured here
}

// loadStep is how much loadProgress must grow to count as work: 16 MB moved or 2 seconds of computing. Answering
// "still loading" once a second takes far less, so a stuck server does not pass for a busy one.
const loadStep = 1000

// look takes a measurement (0: none to be had) and says for how long nothing has moved.
func (w *loadWatch) look(v uint64, now time.Time) time.Duration {
	if v == 0 {
		return 0
	}
	if !w.seen || v < w.last || v-w.last >= loadStep {
		w.last, w.moved, w.seen = v, now, true
	}
	return now.Sub(w.moved)
}

// errReadyTimeout: the server runs but did not answer within the time it was given.
var errReadyTimeout = errors.New("timed out waiting for llama-server to load the model")

// errReadySlow is an errReadyTimeout of a server that was still at work. It is started once more at most, without the
// automatic settings (one of them may be what made it slow), and its file is not checked: both take as long again.
var errReadySlow = fmt.Errorf("%w", errReadyTimeout)

// loadLimitErr says why a load was given up after it had run for so long.
func loadLimitErr(ran, still time.Duration, seen bool) error {
	switch {
	case still >= readyStuck:
		return fmt.Errorf("%w: llama-server was stuck: it neither read nor computed anything for %s. Load the model again; if it happens again, try another llama.cpp build under Settings → Updates", errReadyTimeout, minutesText(still))
	case seen && still < readyLately:
		return fmt.Errorf("%w: it was still working after %s, so the load was slow, not stuck. A faster disk (or, for a pool, a faster network) or a smaller model helps", errReadySlow, minutesText(ran))
	}
	return fmt.Errorf("%w: it did not answer within %s. The model may be too big for this node, or its disk too slow, so try a smaller one or a smaller context", errReadyTimeout, minutesText(ran))
}

func minutesText(d time.Duration) string {
	if m := int(d.Round(time.Minute).Minutes()); m != 1 {
		return fmt.Sprintf("%d minutes", m)
	}
	return "1 minute"
}
