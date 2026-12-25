package main

import (
	"os/exec"
	"testing"
	"time"
)

func TestGameOf(t *testing.T) {
	for _, c := range []struct {
		want string
		args []string
	}{
		{"Half-Life 2", []string{`C:\Program Files (x86)\Steam\steamapps\common\Half-Life 2\hl2.exe`}},
		{"Hades II", []string{`D:\SteamLibrary\SteamApps\Common\Hades II\Ship\Hades2.exe`}},
		{"Fortnite", []string{`C:\Program Files\Epic Games\Fortnite\FortniteGame\Binaries\Win64\FortniteClient-Win64-Shipping.exe`}},
		{"", []string{`C:\Program Files (x86)\Epic Games\Launcher\Portal\Binaries\Win64\EpicGamesLauncher.exe`}},
		{"", []string{`C:\Program Files\Epic Games\UE_5.6\Engine\Binaries\Win64\UnrealEditor.exe`}},
		{"", []string{`C:\Program Files (x86)\Steam\steamapps\common\wallpaper_engine\wallpaper64.exe`}},
		{"", []string{`C:\Program Files (x86)\Steam\steam.exe`}},
		{"VALORANT", []string{`C:\Riot Games\VALORANT\live\VALORANT.exe`}},
		{"", []string{`C:\Riot Games\Riot Client\RiotClientServices.exe`}},
		{"Ведьмак İ", []string{`D:\GOG Games\Ведьмак İ\game.exe`}},
		{"Portal 2", []string{"/Users/a/Library/Application Support/Steam/steamapps/common/Portal 2/portal2_osx"}},
		{"Elden Ring", []string{"/home/a/.local/share/Steam/ubuntu12_32/reaper", "SteamLaunch", "AppId=1", "--",
			"/home/a/.steam/steamapps/common/SteamLinuxRuntime_sniper/_v2-entry-point", "--", "/home/a/.steam/steamapps/common/Proton 9.0/proton", "waitforexitandrun",
			"/home/a/.steam/steamapps/common/Elden Ring/Game/eldenring.exe"}},
		{"", []string{"/usr/bin/vim", "/home/a/.steam/steamapps/common/Elden Ring/notes.txt"}},
		{"", []string{"du", "-s", "/home/a/.steam/steamapps/common/Elden Ring/"}},
		{"", []string{"/x/steamapps/common/file"}},
		{"", nil}, {"", []string{""}}, {"", []string{"\xff\xfe"}},
	} {
		if got := gameOf(c.args); got != c.want {
			t.Errorf("%q: %q, want %q", c.args, got, c.want)
		}
	}
}

func TestYieldToAGame(t *testing.T) {
	now := time.Now()
	y := &gpuYield{on: true}
	step := func(after time.Duration, in yieldIn, want yieldAction, yielding bool) {
		t.Helper()
		now = now.Add(after)
		if got := y.step(in, now); got != want || y.yielding != yielding {
			t.Fatalf("got %v yielding %v, want %v %v", got, y.yielding, want, yielding)
		}
	}
	menu := yieldIn{pct: 3, known: true, looked: true, games: []string{"g"}, cold: true}
	busy := yieldIn{pct: 95, known: true, looked: true, games: []string{"g"}, cold: true}
	over := yieldIn{pct: 1, known: true, looked: true, cold: true}
	step(0, yieldIn{pct: 95, known: true, looked: true, games: []string{"g"}, loaded: true, ours: true}, yieldNone, false) // answering: finish first
	step(time.Second, yieldIn{pct: 3, known: true, looked: true, games: []string{"g"}, loaded: true}, yieldUnload, true)   // no busy stretch needed
	step(20*time.Minute, menu, yieldNone, true)                                                                            // five quiet minutes in a menu do not bring the model back
	step(20*time.Minute, menu, yieldNone, true)
	step(time.Second, busy, yieldNone, true)
	step(time.Second, over, yieldNone, true)
	step(yieldGoneFor-time.Second, over, yieldNone, true)
	step(time.Second, over, yieldReload, false)

	// A tool that sits there without the GPU is ignored in the end, until it uses the GPU.
	loaded := yieldIn{pct: 3, known: true, looked: true, games: []string{"g"}, loaded: true}
	step(time.Minute, loaded, yieldUnload, true)
	step(time.Second, menu, yieldNone, true)
	step(yieldGameIdle, menu, yieldReload, false)
	step(time.Second, yieldIn{pct: 3, known: true}, yieldNone, false) // its own reload: no model, so nobody looked
	step(time.Hour, loaded, yieldNone, false)
	two := loaded
	two.games = []string{"g", "h"} // a real game beside the tool, then the tool alone
	step(time.Second, two, yieldUnload, true)
	two.loaded, two.cold = false, true
	step(time.Second, two, yieldNone, true)
	step(yieldGameIdle, two, yieldReload, false)
	step(time.Second, loaded, yieldNone, false)
	hot := loaded
	hot.pct = 90
	step(time.Second, hot, yieldNone, false)
	step(yieldHotFor, hot, yieldUnload, true)
	step(6*time.Minute, menu, yieldNone, true) // held as a game again
	step(6*time.Minute, menu, yieldNone, true)
	step(time.Second, over, yieldNone, true)
	step(time.Minute, over, yieldReload, false)

	// A model that was unloaded for idleness does not come back for a chat in the middle of a game, nor by itself after.
	step(time.Minute, busy, yieldNone, true)
	step(time.Minute, over, yieldNone, true)
	step(time.Minute, over, yieldNone, false)

	// A pool that was formed meanwhile ends the wait and stays loaded.
	step(time.Minute, menu, yieldNone, true)
	step(time.Second, yieldIn{pct: 95, known: true, looked: true, games: []string{"g"}, loaded: true, pooled: true}, yieldNone, false)
	step(yieldHotFor, yieldIn{pct: 95, known: true, looked: true, games: []string{"g"}, loaded: true, pooled: true}, yieldNone, false)

	// A card that cannot be read: the game counts as busy for as long as it runs.
	blind := yieldIn{looked: true, games: []string{"g"}, cold: true}
	step(time.Minute, blind, yieldNone, true)
	step(2*yieldGameIdle, blind, yieldNone, true)
	step(2*yieldGameIdle, blind, yieldNone, true)
}

// The model a game pushed out is not loaded for a request, and a pooled model is left alone without a word every time.
func TestYieldObserveWithAGame(t *testing.T) {
	n := testNode(t)
	l := n.llama
	l.setYield(true)
	n.games.programs = func() [][]string { return [][]string{{"init"}, {`C:\XboxGames\Forza\Content\forza.exe`}} }
	hb := Heartbeat{GPUUtilPct: []int{4}, VRAMUsedBytes: []uint64{1 << 30}, LoadedModel: "m"}
	now := time.Now()
	in := n.gpuSeen(&hb, now)
	if len(in.games) != 1 || in.games[0] != "Forza" || !in.known || in.pct != 4 {
		t.Fatalf("%+v", in)
	}
	l.mu.Lock()
	l.cold = &ModelLoad{Name: "m"}
	l.mu.Unlock()
	l.yieldObserve(in, now)
	if y, game := l.yieldState(); !y || !game {
		t.Fatal("a game runs and the node does not make room")
	}
	if e := l.wake("m"); e == nil {
		t.Error("a request loaded the model in the middle of a game")
	}
	p := &llamaMgr{n: n, cmd: &exec.Cmd{}, ready: true, opts: ModelLoad{Name: "m", RPC: []string{"x:1"}}}
	p.yield.on = true
	if !p.opts.pooled() {
		t.Fatal("the test's model is not pooled")
	}
	if p.yieldObserve(in, now); p.isYielding() {
		t.Error("a pooled model was asked to make room")
	}
	hb.GPUUtilPct = nil
	if in := n.gpuSeen(&hb, now); in.looked {
		t.Error("a machine without a GPU looks for games")
	}
}
