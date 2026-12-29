package main

import (
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"
)

// What a node reports is another machine's word. A node holds a key, but a broken or hostile one can still
// send any number, and one value that cannot be written as JSON (a float beyond float32 once it is charted,
// or a sum that became infinite) made every page that lists nodes come back empty. So reports are brought
// into range once, here, as they arrive (handleNodeMessage), and the code that reads them need not check.

const (
	maxReportedGPUs    = 64      // per-GPU lists in a heartbeat
	maxReportedJobs    = 4096    // running job ids in a heartbeat
	maxReportedText    = 8 << 10 // free text in a report (an error message, a model name)
	maxReportedPowerW  = 100_000 // watts one machine can draw
	maxReportedTempC   = 1000
	maxReportedSpeed   = 1e6     // tokens per second
	maxReportedBytes   = 1 << 60 // any size in bytes
	maxReportedCounter = 1 << 30
)

// clampF brings a reported number into [lo, hi]; a value that is not a number becomes lo.
func clampF(v, lo, hi float64) float64 {
	if math.IsNaN(v) || v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampI[T ~int | ~int64](v, lo, hi T) T { return max(lo, min(v, hi)) }

func clampU(v uint64) uint64 { return min(v, maxReportedBytes) }

// cutText keeps the start of a reported text.
func cutText(s string) string {
	return clipBytes(s, maxReportedText)
}

// clean brings a heartbeat's numbers and lists into range.
func (hb *Heartbeat) clean() {
	hb.CPUPct = clampF(hb.CPUPct, 0, 100)
	hb.PowerW = clampF(hb.PowerW, 0, maxReportedPowerW)
	hb.RAMUsedBytes, hb.RAMTotalBytes, hb.SwapUsedBytes = clampU(hb.RAMUsedBytes), clampU(hb.RAMTotalBytes), clampU(hb.SwapUsedBytes)
	if len(hb.GPUUtilPct) > maxReportedGPUs {
		hb.GPUUtilPct = hb.GPUUtilPct[:maxReportedGPUs]
	}
	for i, v := range hb.GPUUtilPct {
		hb.GPUUtilPct[i] = clampI(v, 0, 100)
	}
	if len(hb.GPUTempC) > maxReportedGPUs {
		hb.GPUTempC = hb.GPUTempC[:maxReportedGPUs]
	}
	for i, v := range hb.GPUTempC {
		hb.GPUTempC[i] = clampI(v, 0, maxReportedTempC)
	}
	if len(hb.VRAMUsedBytes) > maxReportedGPUs {
		hb.VRAMUsedBytes = hb.VRAMUsedBytes[:maxReportedGPUs]
	}
	for i, v := range hb.VRAMUsedBytes {
		hb.VRAMUsedBytes[i] = clampU(v)
	}
	if len(hb.RunningJobs) > maxReportedJobs {
		hb.RunningJobs = hb.RunningJobs[:maxReportedJobs]
	}
	hb.Workspaces = clampI(hb.Workspaces, 0, maxReportedCounter)
	hb.InferenceBusy = clampI(hb.InferenceBusy, 0, maxReportedCounter)
	hb.ModelsBytes = clampI(hb.ModelsBytes, 0, maxReportedBytes)
	hb.PackageStoreBytes = clampI(hb.PackageStoreBytes, 0, maxReportedBytes)
	hb.OOMKills, hb.ServerCrashes, hb.LastCrash = min(hb.OOMKills, maxReportedCounter), clampI(hb.ServerCrashes, 0, maxReportedCounter), cutText(hb.LastCrash)
	hb.LoadedModel, hb.LlamaError, hb.Engine, hb.RPCEndpoint, hb.PausedBy = cleanModelName(hb.LoadedModel), cutText(hb.LlamaError), cutText(hb.Engine), cutText(hb.RPCEndpoint), cutText(hb.PausedBy)
	if !versionNameRe.MatchString(hb.OldProgram) {
		hb.OldProgram = ""
	}
	if b := hb.Battery; b != nil {
		b.Percent = clampI(b.Percent, -1, 100)
	}
	hb.Agent.clean()
	if s := hb.Storage; s != nil {
		s.Models, s.Packages, s.Runtimes, s.Other = clampI(s.Models, 0, maxReportedBytes), clampI(s.Packages, 0, maxReportedBytes), clampI(s.Runtimes, 0, maxReportedBytes), clampI(s.Other, 0, maxReportedBytes)
		s.ChatCaches, s.Total = clampI(s.ChatCaches, 0, maxReportedBytes), clampI(s.Total, 0, maxReportedBytes)
		s.PoolCache = clampI(s.PoolCache, 0, maxReportedBytes)
		s.DiskFree, s.DiskTotal = clampU(s.DiskFree), clampU(s.DiskTotal)
	}
}

// maxReportedUptimeS is a century: anything longer would overflow a duration.
const maxReportedUptimeS = 100 * 366 * 24 * 3600

// clean brings a hello's numbers into range.
func (h *Hello) clean() {
	clampFloats(h)
	h.UptimeS, h.MachineUptimeS = clampI(h.UptimeS, 0, maxReportedUptimeS), clampI(h.MachineUptimeS, 0, maxReportedUptimeS)
	h.MissingGPUs = h.MissingGPUs[:min(len(h.MissingGPUs), maxReportedGPUs)]
	h.GPUTrouble = cutText(h.GPUTrouble)
	h.LinkStory, h.RunID, h.SawLine = cutText(h.LinkStory), cleanText(h.RunID, 64), cleanText(h.SawLine, 64)
	h.LoadedModel = cleanModelName(h.LoadedModel)
	// A model whose file names do not stay in its folder is not a model this node holds (modelFileInside).
	h.Models = slices.DeleteFunc(h.Models, func(m ModelInfo) bool { return !modelFilesInside(m.Files) })
	h.StrayModels = slices.DeleteFunc(h.StrayModels, func(m StrayModel) bool { return !modelFilesInside(m.Files) })
}

// clean brings the speeds and counts a node measured for one model call into range.
func (o *InferenceOutput) clean() {
	o.TokensPerSec = clampF(o.TokensPerSec, 0, maxReportedSpeed)
	o.PromptTPS = clampF(o.PromptTPS, 0, maxReportedSpeed)
	o.PromptTokens = clampI(o.PromptTokens, 0, maxReportedCounter)
	o.CachedTokens = clampI(o.CachedTokens, 0, maxReportedCounter)
	o.OutputTokens = clampI(o.OutputTokens, 0, maxReportedCounter)
	o.ThinkSecs = clampI(o.ThinkSecs, 0, maxReportedCounter)
	o.FirstTokenMS = clampI(o.FirstTokenMS, 0, maxReportedCounter)
}

// maxReportedFloat bounds every other reported number that is not a whole one (speeds, ratios, timings in a
// hello or an operation status). It is far above anything real and small enough that sums and products of
// a few of them stay finite, also as a float32.
const maxReportedFloat = 1e15

// clampFloats walks a decoded report and brings every float in it into ±maxReportedFloat. v is a pointer.
func clampFloats(v any) { clampFloatsIn(reflect.ValueOf(v), 0) }

func clampFloatsIn(v reflect.Value, depth int) {
	if depth > 32 {
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			clampFloatsIn(v.Elem(), depth+1)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				clampFloatsIn(v.Field(i), depth+1)
			}
		}
	case reflect.Slice, reflect.Array:
		if k := v.Type().Elem().Kind(); k == reflect.Uint8 || k == reflect.String || k == reflect.Int || k == reflect.Bool {
			return // bytes, names and counts hold no floats
		}
		for i := 0; i < v.Len(); i++ {
			clampFloatsIn(v.Index(i), depth+1)
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			e := it.Value()
			if k := e.Kind(); k == reflect.Float64 || k == reflect.Float32 {
				f := reflect.New(e.Type()).Elem()
				f.SetFloat(clampF(e.Float(), -maxReportedFloat, maxReportedFloat))
				v.SetMapIndex(it.Key(), f)
			} else {
				clampFloatsIn(e, depth+1) // pointers and slices in a map are changed in place
			}
		}
	case reflect.Float32, reflect.Float64:
		if v.CanSet() {
			v.SetFloat(clampF(v.Float(), -maxReportedFloat, maxReportedFloat))
		}
	}
}

// nodeBodyLimit is the largest body the controller reads for each kind of status report. A report is kept
// and sent on to every open page, so one of many megabytes (the connection allows 32 MB, for job results)
// would be paid for again on every refresh. Kinds not listed are bounded by the connection alone.
var nodeBodyLimit = map[string]int{
	"node.hello":         4 << 20, // lists every model file and tool on the node
	"node.hello_update":  4 << 20,
	"node.heartbeat":     1 << 20,
	"node.op_status":     1 << 20,
	"node.update_status": 1 << 20,
	"node.repin_ack":     4 << 10,
	"ws.closed":          64 << 10,
	"mcp.install_status": 4 << 20,
	"mcp.started":        16 << 10,
	"mcp.reply":          4 << 20,
	"mcp.exit":           256 << 10,
}

// nodeBodyTooBig reports whether a message's body is over the limit for its kind.
func nodeBodyTooBig(typ string, body []byte) bool {
	limit, ok := nodeBodyLimit[typ]
	return ok && len(body) > limit
}

// modelFileInside says whether p, the name of one file of a model, stays inside the model's folder on any
// system: a relative path with forward slashes and no "..", drive letter, backslash or NUL. A file list
// comes from another machine (a node's manifest) or from a saved record, and it is joined to a folder on the
// controller, so every list is checked with this before it is kept, and again where a file is opened.
func modelFileInside(p string) bool {
	return p != "" && p != "." && len(p) <= 1024 && !strings.ContainsAny(p, "\\\x00:") && filepath.IsLocal(filepath.FromSlash(p))
}

// modelFilesInside is modelFileInside for a whole list.
func modelFilesInside(files []ModelFile) bool {
	for _, f := range files {
		if !modelFileInside(f.Path) {
			return false
		}
	}
	return true
}

// cleanModelName keeps what a model's name is made of (letters, digits and . _ - / : + @) and at most 200
// characters. The name a node reports is put in front of chat models as it is (cluster_status), so it
// must not be able to hold a sentence.
func cleanModelName(s string) string {
	// A name an attached engine may use (no blanks, quotes or control characters) stays as it is: the node
	// refuses requests under any other spelling. Anything else is cut down to the characters of a name.
	if validEngineModel(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 200 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-/:+@", r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
