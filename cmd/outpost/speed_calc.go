package main

// The speed calculator behind the chat tool estimate_speed.
//
// A model that is asked "how fast would X run on Y?" guesses, and the guesses
// are often wrong (a mixture-of-experts model called slower than a dense one,
// a bandwidth figure from the wrong chip). Here the number comes from code.
// Generating a token reads the model's active weights once, so
//
//	tok/s = memory bandwidth x efficiency / bytes read per token
//
// For a mixture of experts, "bytes read per token" is the active experts only
// (ModelShape.ActiveBytes from the GGUF header), not the file size.
//
// Nothing here is a table of chips. Bandwidth comes from, in order: a speed
// measured on the node itself (a benchmark of another model on that node
// scales to this one), the node's measured memory read (CPU nodes), or a
// figure the person or the model supplies for hypothetical hardware. The
// answer always says which one it used, so it can be corrected.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	// Share of the peak memory bandwidth that llama.cpp decoding reaches on a GPU or unified memory.
	// Taken as a range because it varies by chip, backend and model; a measurement narrows it.
	decodeEffLow  = 0.55
	decodeEffHigh = 0.85
	// A mixture of experts reads scattered experts and runs a router each token, so it can reach
	// less of the bandwidth than its byte count suggests.
	moeDecodeFactor = cpuMoEFactor
	// Range around a figure scaled from a measurement on the same node.
	calibratedSpread = 0.15
	// Share of unified or system memory a model and its context may take before it is a squeeze.
	usableMemShare = 0.75
)

// speedInput describes one question. Zero values mean "not given".
type speedInput struct {
	FileBytes   int64   // size of the model's weights
	ActiveBytes int64   // bytes one token reads; 0 = the whole file (dense)
	Sparse      bool    // mixture of experts
	ActiveNote  string  // where the active size came from, for the answer
	BandwidthGB float64 // peak memory bandwidth of the hardware, GB/s
	BandwidthBy string  // where that figure came from
	// Measured speed on the hardware with another model: tok/s of a model whose weights read BenchActive bytes.
	BenchTPS    float64
	BenchActive int64
	BenchSparse bool
	BenchModel  string
	MemoryBytes int64 // memory the model may use (VRAM, or unified memory), 0 = unknown
	UsableBytes int64 // what of MemoryBytes a model may take there; 0 = usableMemShare of it
	NeedBytes   int64 // memory the model takes, from its header; 0 = worked out from FileBytes
	Ctx         int
}

// speedResult is the calculator's answer.
type speedResult struct {
	Low, High float64 // decode tok/s
	Basis     string  // how the range was reached
	Fit       string  // "", or whether the model fits in memory
	OK        bool    // false when there was nothing to calculate from
	Missing   string  // what is needed when OK is false
}

func calcSpeed(in speedInput) speedResult {
	active := in.ActiveBytes
	if active <= 0 {
		active = in.FileBytes
	}
	if active <= 0 {
		return speedResult{Missing: "the model's size"}
	}
	var r speedResult
	sparseF := 1.0
	if in.Sparse {
		sparseF = moeDecodeFactor
	}
	switch {
	case in.BenchTPS > 0 && in.BenchActive > 0:
		// Bytes per second this hardware really moved, with the router cost taken out for a sparse bench model.
		benchF := 1.0
		if in.BenchSparse {
			benchF = moeDecodeFactor
		}
		eff := in.BenchTPS * float64(in.BenchActive) / benchF
		mid := eff * sparseF / float64(active)
		r.Low, r.High = mid*(1-calibratedSpread), mid*(1+calibratedSpread)
		r.Basis = fmt.Sprintf("scaled from the speed measured on this hardware with %s (%.1f tok/s)", firstNonEmpty(in.BenchModel, "another model"), in.BenchTPS)
	case in.BandwidthGB > 0:
		bw := in.BandwidthGB * 1e9 / float64(active) * sparseF
		r.Low, r.High = bw*decodeEffLow, bw*decodeEffHigh
		r.Basis = fmt.Sprintf("memory bandwidth %.0f GB/s (%s) x %.0f-%.0f%% efficiency", in.BandwidthGB, firstNonEmpty(in.BandwidthBy, "as given"), decodeEffLow*100, decodeEffHigh*100)
	default:
		return speedResult{Missing: "the memory bandwidth of the hardware (GB/s) or a measured speed"}
	}
	if in.Sparse {
		r.Basis += fmt.Sprintf(", reading only the active experts (%.1f GB of %.1f GB per token)", float64(active)/1e9, float64(in.FileBytes)/1e9)
	}
	r.OK = true
	if in.MemoryBytes > 0 && in.FileBytes > 0 {
		need := in.NeedBytes
		if need <= 0 {
			need = estimateModelBytes(in.FileBytes, in.Ctx)
		}
		ctx := in.Ctx
		if ctx <= 0 {
			ctx = 8192
		}
		usable, share := int64(float64(in.MemoryBytes)*usableMemShare), usableMemShare
		if in.UsableBytes > 0 {
			usable, share = in.UsableBytes, float64(in.UsableBytes)/float64(in.MemoryBytes)
		}
		if need <= usable {
			r.Fit = fmt.Sprintf("Fits: needs about %.1f GB with %d tokens of context; about %.1f GB of %.0f GB is usable (%.0f%% of the memory).", float64(need)/1e9, ctx, float64(usable)/1e9, float64(in.MemoryBytes)/1e9, share*100)
		} else {
			r.Fit = fmt.Sprintf("Does not fit well: needs about %.1f GB with %d tokens of context, only about %.1f GB of %.0f GB is usable (%.0f%% of the memory).", float64(need)/1e9, ctx, float64(usable)/1e9, float64(in.MemoryBytes)/1e9, share*100)
		}
	}
	return r
}

// text is what the model reads back. It states the inputs so the person can correct them.
func (r speedResult) text(model string, in speedInput) string {
	if !r.OK {
		return "Cannot estimate the speed of " + model + " yet: it needs " + r.Missing + ". Ask the person or look it up, then call estimate_speed again with bandwidth_gbs."
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s: about %.0f-%.0f tokens/s when generating (decode).\n", model, r.Low, r.High)
	sb.WriteString("Basis: " + r.Basis + ".\n")
	if in.Sparse {
		sb.WriteString("This is a mixture-of-experts model (" + firstNonEmpty(in.ActiveNote, "active size from its header") + "), so it generates much faster than a dense model of the same file size.\n")
	}
	if r.Fit != "" {
		sb.WriteString(r.Fit + "\n")
	}
	sb.WriteString("Reading the prompt (prefill) is limited by compute, not bandwidth, so long prompts take longer than this suggests. Tell the person the bandwidth assumed so they can correct it; do not substitute your own speed figures.")
	return sb.String()
}

var moeNameRe = regexp.MustCompile(`(\d+(?:\.\d+)?)b[-_ ]?a(\d+(?:\.\d+)?)b`)

// activeFromName reads "35B-A3B" style names: a rough active share when no header is known.
func activeFromName(name string) (frac float64, ok bool) {
	m := moeNameRe.FindStringSubmatch(strings.ToLower(name))
	if m == nil {
		return 0, false
	}
	total, _ := strconv.ParseFloat(m[1], 64)
	act, _ := strconv.ParseFloat(m[2], 64)
	if total <= 0 || act <= 0 || act >= total {
		return 0, false
	}
	return act / total, true
}
