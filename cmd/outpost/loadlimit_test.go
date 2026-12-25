package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const gib = int64(1) << 30

func TestLoadLimitFollowsTheModelsSize(t *testing.T) {
	for _, tc := range []struct {
		bytes  int64
		pooled bool
		want   time.Duration
	}{
		{0, false, 15 * time.Minute},
		{-1, false, 15 * time.Minute},
		{3 * gib, false, 16 * time.Minute},
		{217 * gib, false, 15*time.Minute + 217*20*time.Second}, // the catalog's biggest DeepSeek: 87 minutes
		{217 * gib, true, 15*time.Minute + 217*40*time.Second},
		{5000 * gib, true, readyMax},
		{1 << 62, false, readyMax},
	} {
		if got := loadLimit(tc.bytes, tc.pooled); got != tc.want {
			t.Errorf("%d GiB, pooled %v: %v, want %v", tc.bytes/gib, tc.pooled, got, tc.want)
		}
	}
	// No model of the catalog is held to a limit its files cannot make from a disk that reads 100 MB/s.
	for _, ce := range modelCatalog {
		if need := time.Duration(float64(ce.Bytes) / 100e6 * float64(time.Second)); loadLimit(ce.Bytes, false) < need {
			t.Errorf("%s needs %v at 100 MB/s and gets %v", ce.ID, need, loadLimit(ce.Bytes, false))
		}
	}
}

// The controller's wait is only a backstop: it must outlast the node's, or it reports a load as failed that goes on.
func TestControllerWaitsLongerThanTheNode(t *testing.T) {
	c := &Controller{models: map[string]*ModelRec{
		"big":   {Name: "big", Files: []ModelFile{{Path: "a", Bytes: 100 * gib}, {Path: "b", Bytes: 117 * gib}}},
		"draft": {Name: "draft", Files: []ModelFile{{Path: "a", Bytes: 9 * gib}}},
	}}
	for _, ml := range []ModelLoad{{Name: "big"}, {Name: "big", RPCPeers: []RPCPeer{{Addr: "192.0.2.2:8444"}}}, {Name: "big", Draft: "draft"}, {Name: "gone"}} {
		node := loadLimit(c.loadBytes(ml.Name, ml.Draft), ml.pooled())
		if got := c.loadWait(ml); got <= 4*node {
			t.Errorf("%+v: the controller waits %v and the node may take %v, four times", ml, got, node)
		}
	}
	if alone, pool := c.loadWait(ModelLoad{Name: "big"}), c.loadWait(ModelLoad{Name: "big", RPCPeers: []RPCPeer{{}}}); pool <= alone {
		t.Errorf("a pool gets %v and one node %v", pool, alone)
	}
	if got := c.chatLoadLimit("big"); got <= chatLoadTimeout+time.Hour {
		t.Errorf("a chat that loads the big model waits %v", got)
	}
}

// bigSick makes a node with a 200 GB model (a file with nothing in it) whose server does not become ready, and the
// plain limit cut to a second.
func bigSick(t *testing.T) (*llamaMgr, *runtimeRecord, string) {
	t.Helper()
	l, rt, _ := fakeLlamaProc(t)
	if runtime.GOOS != "linux" {
		t.Skip("a server's work is only measured on Linux")
	}
	t.Cleanup(l.stop)
	sick := filepath.Join(t.TempDir(), "sick")
	t.Setenv("OUTPOST_FAKE_SICK", sick)
	if err := os.WriteFile(sick, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(l.n.modelsDir(), "big")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "big.gguf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "big.gguf"), 200*gib); err != nil {
		t.Skip("no sparse files here:", err)
	}
	limit, stuck := readyLimit, readyStuck
	readyLimit = time.Second
	t.Cleanup(func() { readyLimit, readyStuck = limit, stuck })
	return l, rt, sick
}

// A big model on a slow disk: its server works past the plain limit and then answers. It was given up at the limit.
func TestBigModelLoadsPastThePlainLimit(t *testing.T) {
	l, rt, sick := bigSick(t)
	t.Setenv("OUTPOST_FAKE_BUSY", "1")
	time.AfterFunc(4*time.Second, func() { os.Remove(sick) })
	epoch, _ := l.stopIf(l.begin())
	if err := l.startAndWait(rt, ModelLoad{Name: "big"}, "/nonexistent.gguf", "model.load", epoch); err != nil {
		t.Fatalf("given up: %v", err)
	}
}

// The same model with a server that hangs: it does not get the hour and more that its size allows.
func TestBigModelThatHangsIsGivenUpEarly(t *testing.T) {
	l, rt, _ := bigSick(t)
	readyStuck = 3 * time.Second
	epoch, _ := l.stopIf(l.begin())
	start := time.Now()
	err := l.startAndWait(rt, ModelLoad{Name: "big"}, "/nonexistent.gguf", "model.load", epoch)
	if !errors.Is(err, errReadyTimeout) || !strings.Contains(err.Error(), "stuck") {
		t.Fatalf("got %v", err)
	}
	if errors.Is(err, errReadySlow) {
		t.Error("a hang must be tried again without the automatic settings, and this says it was only slow")
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("it took %v", took)
	}
}

// A load that runs out of time while its server works says so, and is not repeated with other settings.
func TestSlowLoadSaysThatItWasSlow(t *testing.T) {
	l, rt, _ := bigSick(t)
	t.Setenv("OUTPOST_FAKE_BUSY", "1")
	epoch, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "big"}, "/nonexistent.gguf", 0, epoch); err != nil {
		t.Fatal(err)
	}
	err := l.waitReady(epoch, 3*time.Second)
	if !errors.Is(err, errReadySlow) || !errors.Is(err, errReadyTimeout) || !strings.Contains(err.Error(), "slow, not stuck") {
		t.Fatalf("got %v", err)
	}
}

// Whether the server was slow or stuck is only said when it is known.
func TestLoadLimitErrSaysOnlyWhatIsKnown(t *testing.T) {
	for _, tc := range []struct {
		still time.Duration
		seen  bool
		word  string
		slow  bool
	}{
		{0, true, "slow, not stuck", true},
		{5 * time.Minute, true, "did not answer within 15 minutes", false}, // quiet for a while: it may hang
		{readyStuck, true, "was stuck", false},
		{0, false, "did not answer within 15 minutes", false}, // not measured (Windows, macOS)
	} {
		err := loadLimitErr(15*time.Minute, tc.still, tc.seen)
		if !errors.Is(err, errReadyTimeout) || errors.Is(err, errReadySlow) != tc.slow || !strings.Contains(err.Error(), tc.word) {
			t.Errorf("still for %v, seen %v: %v", tc.still, tc.seen, err)
		}
	}
}

// Answering "still loading" is not work: the numbers must differ by a whole step.
func TestLoadWatchIgnoresSmallMoves(t *testing.T) {
	var w loadWatch
	at := time.Unix(1000, 0)
	if w.look(0, at) != 0 || w.seen {
		t.Error("no measurement counted as one")
	}
	w.look(5000, at)
	if got := w.look(5000+loadStep-1, at.Add(time.Minute)); got != time.Minute {
		t.Errorf("a small move reset the watch: %v", got)
	}
	if got := w.look(5000+loadStep, at.Add(2*time.Minute)); got != 0 {
		t.Errorf("a whole step did not: %v", got)
	}
}
