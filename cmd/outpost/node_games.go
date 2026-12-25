package main

// Spotting a game by its program. Game stores keep every game in a folder of its own below one of a few known names, so
// a program that runs from there is a game, or one of the tools some stores also sell (notGames). The folder's name
// goes to the node's own log only: what somebody plays is not the cluster's business.

import (
	"strings"
	"sync"
	"time"

	"outpost/internal/platform"
)

// gameFolders are the folders stores install games into, with / between the parts and in small letters.
var gameFolders = []string{
	"/steamapps/common/", "/epic games/", "/gog galaxy/games/", "/gog games/", "/xboxgames/", "/riot games/",
	"/ea games/", "/ubisoft game launcher/games/", "/games/heroic/",
}

// notGames are folders in those places that hold something else: the stores' own programs, and tools that people keep
// open all day. A name counts when the folder's name begins with it.
var notGames = []string{
	"launcher", "epic online services", "directxredist", "ue_", "riot client", "steamworks", "steamlinuxruntime",
	"proton", "steamvr", "steam controller", "wallpaper_engine", "blender", "obs studio", "soundpad", "lossless scaling",
	"godot", "krita", "aseprite", "rpg maker", "gamemaker", "displayfusion", "fences", "rainmeter", "vtube studio",
	"voicemod", "sharex", "fpsvr", "ovr", "driver booster", "3dmark", "sourcefilmmaker", "source sdk", "crosshair",
}

// slashLower writes a path with / and small letters. Only A to Z change, so places in it are the same as in p.
func slashLower(p string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\\':
			return '/'
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return r
	}, strings.ToValidUTF8(p, "?"))
}

// gameInPath is the name of the game a program's path belongs to, "" for none.
func gameInPath(path string) string {
	path = strings.ToValidUTF8(path, "?")
	low := slashLower(path)
	for _, f := range gameFolders {
		i := strings.Index(low, f)
		if i < 0 {
			continue
		}
		i += len(f)
		end := strings.IndexByte(low[i:], '/')
		if end <= 0 { // a file beside the games
			continue
		}
		name := low[i : i+end]
		tool := false
		for _, t := range notGames {
			tool = tool || strings.HasPrefix(name, t)
		}
		if !tool {
			return path[i : i+end]
		}
	}
	return ""
}

// gameOf is the game a running program belongs to, from its command line. Only the program itself counts, not what it
// was asked to open (an editor with a game's file is no game), except for the small program with which Steam on Linux
// starts every game and which stays until the game ends: it names the game after its own words.
func gameOf(args []string) string {
	if len(args) == 0 {
		return ""
	}
	if g := gameInPath(args[0]); g != "" {
		return g
	}
	if len(args) > 2 && args[1] == "SteamLaunch" {
		for _, a := range args[2:] {
			if g := gameInPath(a); g != "" {
				return g
			}
		}
	}
	return ""
}

// gameWatch remembers the last look at the running programs.
type gameWatch struct {
	mu       sync.Mutex
	programs func() [][]string // nil: the machine's own (tests set it)
	at       time.Time
	game     string
}

// now is the game that runs, "" for none. It looks at most every platform.ProgramsEvery.
func (g *gameWatch) now(now time.Time) string {
	g.mu.Lock()
	if !g.at.IsZero() && now.Sub(g.at) < platform.ProgramsEvery {
		defer g.mu.Unlock()
		return g.game
	}
	g.at = now
	list := g.programs
	g.mu.Unlock()
	if list == nil {
		list = platform.Programs
	}
	// The same game must be named every time, whatever order the programs come in: the first by name.
	found := ""
	for _, args := range list() {
		if s := gameOf(args); s != "" && (found == "" || s < found) {
			found = s
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.game = found
	return found
}
