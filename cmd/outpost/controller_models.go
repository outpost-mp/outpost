package main

// Controller side of models: downloads GGUF files from Hugging Face once,
// serves them to nodes, and runs the "load this model on that node" pipeline
// (install llama.cpp → push model → start llama-server).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"outpost/internal/netguard"
)

type CatalogEntry struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Repo     string   `json:"repo"`
	Files    []string `json:"files"`
	Bytes    int64    `json:"bytes"`
	For      string   `json:"for"`
	Notes    string   `json:"notes"`
	Ctx      int      `json:"ctx"` // suggested context size
	MinRAMGB int      `json:"min_ram_gb"`
	Coding   bool     `json:"coding"`            // a good local coding model; ranked in Suggested
	License  string   `json:"license,omitempty"` // the model's license in a few words, shown on the Models page
	MMProj   string   `json:"mmproj,omitempty"`  // vision projector file in the same repo; its size is included in Bytes
	// Embedding marks a model that turns text into vectors (embed.go). It is never offered as a chat or task model.
	Embedding bool `json:"embedding,omitempty"`
	// Speech marks a speech-to-text model (speech.go): an audio projector rides along, but it is never a chat, vision or task model.
	Speech bool `json:"speech,omitempty"`
	// Rerank marks a reranker model (rerank.go): it re-orders search results and is never a chat, vision or task model.
	Rerank bool `json:"rerank,omitempty"`
	// Decision marks a decision model (decide.go): it picks from a short list of answers (where a project chat message
	// belongs) and never writes text, so it is never a chat, vision or task model.
	Decision bool `json:"decision,omitempty"`
	// ResidentBytes is how much of the files must stay in memory when that is less than Bytes: a model
	// with a big lookup table that llama.cpp reads from disk on demand (DeepSeek V4.1 Flash's Engram).
	// The fit estimates use it in place of Bytes; 0 means all of it.
	ResidentBytes int64 `json:"resident_bytes,omitempty"`
	// NeedsBuild names a llama.cpp build a stock download may not have, such as a pull request
	// ("llama.cpp PR #30817"). The page shows it next to the model, and it is never suggested automatically.
	NeedsBuild string `json:"needs_build,omitempty"`
	// MinBuild and PicturesBuild are the first llama.cpp build (b number) that runs the model and that reads pictures
	// with it, where the architecture alone does not say (model_needs.go). 0 is nothing special.
	MinBuild      int `json:"min_build,omitempty"`
	PicturesBuild int `json:"pictures_build,omitempty"`
	// Hidden keeps an older model out of the suggestions (Suggested, best-fit ranking, hands-off placement).
	// It stays in the catalog, can be picked by hand, and models already downloaded keep working.
	Hidden bool `json:"hidden,omitempty"`
}

// memBytes is the memory the weights of the named model take: its catalog ResidentBytes, or the file size.
func memBytes(name string, fileBytes int64) int64 {
	for _, e := range catalogNow() {
		if e.ID == name && e.ResidentBytes > 0 && e.ResidentBytes < fileBytes {
			return e.ResidentBytes
		}
	}
	return fileBytes
}

// isMMProj reports whether a model file is a vision projector (loaded with
// llama-server's --mmproj) rather than the model itself.
func isMMProj(file string) bool { return strings.Contains(strings.ToLower(path.Base(file)), "mmproj") }

// File names and sizes checked against Hugging Face on 2026-10-24 (the Qwen3.6 and Gemma 4 sizes are rounded from the web listing, not exact).
var modelCatalog = []CatalogEntry{
	{ID: "qwen3.5-0.8b-q4km", License: "Apache 2.0", MinBuild: 7990, Label: "Qwen3.5 0.8B (Q4_K_M)", Repo: "unsloth/Qwen3.5-0.8B-GGUF",
		Files: []string{"Qwen3.5-0.8B-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 738000000, For: "2 GB machines, old laptops, Raspberry Pi class boards",
		Notes: "The smallest chat model that reads images (Vision), Apache 2.0. Short answers and simple questions only; it loops easily with thinking on, so use it without. Context is limited to 4096 so it fits 2 GB. Needs a current llama.cpp build. File names and sizes read from Hugging Face on 2026-12-02.", Ctx: 4096, MinRAMGB: 2},
	{ID: "qwen2.5-coder-0.5b-q4km", License: "Apache 2.0", Coding: true, Label: "Qwen2.5-Coder 0.5B Instruct (Q4_K_M)", Repo: "Qwen/Qwen2.5-Coder-0.5B-Instruct-GGUF",
		Files: []string{"qwen2.5-coder-0.5b-instruct-q4_k_m.gguf"}, Bytes: 491000000, For: "2 GB machines",
		Notes: "The smallest coding model that is still useful: single functions, shell one-liners, explaining a snippet. Apache 2.0. Weak at anything bigger. Context is limited to 4096 so it fits 2 GB.", Ctx: 4096, MinRAMGB: 2},
	{ID: "qwen2.5-coder-3b-q4km", License: "Qwen Research (non-commercial)", Coding: true, Hidden: true, Label: "Qwen2.5-Coder 3B Instruct (Q4_K_M)", Repo: "Qwen/Qwen2.5-Coder-3B-Instruct-GGUF",
		Files: []string{"qwen2.5-coder-3b-instruct-q4_k_m.gguf"}, Bytes: 2104932800, For: "Test VMs, 4 GB RAM CPU nodes",
		Notes: "Small and quick on CPU. Good for testing the pipeline; weak at multi-file code.", Ctx: 8192, MinRAMGB: 4},
	{ID: "qwen2.5-coder-7b-q4km", License: "Apache 2.0", Coding: true, Hidden: true, Label: "Qwen2.5-Coder 7B Instruct (Q4_K_M)", Repo: "bartowski/Qwen2.5-Coder-7B-Instruct-GGUF",
		Files: []string{"Qwen2.5-Coder-7B-Instruct-Q4_K_M.gguf"}, Bytes: 4683074336, For: "CPU nodes with 8 GB+ RAM",
		Notes: "Solid for narrow tasks like one function and its tests.", Ctx: 8192, MinRAMGB: 8},
	{ID: "qwen2.5-coder-14b-q4km", License: "Apache 2.0", Coding: true, Hidden: true, Label: "Qwen2.5-Coder 14B Instruct (Q4_K_M)", Repo: "bartowski/Qwen2.5-Coder-14B-Instruct-GGUF",
		Files: []string{"Qwen2.5-Coder-14B-Instruct-Q4_K_M.gguf"}, Bytes: 8988111072, For: "a 16 GB GPU, smaller model",
		Notes: "Fits fully in 16 GB VRAM with room for context.", Ctx: 16384, MinRAMGB: 12},
	{ID: "qwen3-coder-30b-a3b-q4km", License: "Apache 2.0", MinBuild: 5092, Coding: true, Label: "Qwen3-Coder 30B-A3B Instruct (Q4_K_M)", Repo: "unsloth/Qwen3-Coder-30B-A3B-Instruct-GGUF",
		Files: []string{"Qwen3-Coder-30B-A3B-Instruct-Q4_K_M.gguf"}, Bytes: 18556689568, For: "a 16 GB GPU — default worker",
		Notes: "Mixture of experts, ~3B active per token, so it is fast. llama.cpp keeps what does not fit in VRAM in system RAM.", Ctx: 16384, MinRAMGB: 24},
	{ID: "devstral-small-2-24b-q4km", License: "Apache 2.0", MinBuild: 7216, Coding: true, Label: "Devstral Small 2 24B (Q4_K_M)", Repo: "unsloth/Devstral-Small-2-24B-Instruct-2512-GGUF",
		Files: []string{"Devstral-Small-2-24B-Instruct-2512-Q4_K_M.gguf"}, Bytes: 14334446752, For: "a 16 GB GPU — alternative",
		Notes: "Built for agentic coding; fits a 16 GB card. Compare it with Qwen3-Coder on your tasks.", Ctx: 16384, MinRAMGB: 16},
	{ID: "qwen3-coder-next-q4km", License: "Apache 2.0", MinBuild: 7186, Coding: true, Label: "Qwen3-Coder-Next 80B-A3B (Q4_K_M)", Repo: "unsloth/Qwen3-Coder-Next-GGUF",
		Files: []string{"Qwen3-Coder-Next-Q4_K_M.gguf"}, Bytes: 48528320544, For: "a large-RAM CPU node (64 GB+)",
		Notes: "~3B active per token, so reasonable on many CPU cores. Planner-quality local model.", Ctx: 32768, MinRAMGB: 64},
	{ID: "qwen3.6-35b-a3b-q4km", License: "Apache 2.0", MinBuild: 7990, Coding: true, Label: "Qwen3.6 35B-A3B (Q4_K_M)", Repo: "unsloth/Qwen3.6-35B-A3B-GGUF",
		Files: []string{"Qwen3.6-35B-A3B-UD-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 23000000000, For: "a large-RAM CPU node, or a 16 GB GPU with RAM offload",
		Notes: "Newer than Qwen3-Coder 30B-A3B; ~3B active per token. Reads images (Vision). Needs a current llama.cpp build. Compare it with Qwen3-Coder on your tasks.", Ctx: 16384, MinRAMGB: 32},
	{ID: "qwen3.6-27b-q4km", License: "Apache 2.0", MinBuild: 7990, Coding: true, Hidden: true, Label: "Qwen3.6 27B (Q4_K_M)", Repo: "unsloth/Qwen3.6-27B-GGUF",
		Files: []string{"Qwen3.6-27B-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 17700000000, For: "16 GB GPUs with RAM offload",
		Notes: "Dense, so slower per token than the A3B models and a tight fit in 16 GB VRAM. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 8192, MinRAMGB: 24},
	{ID: "gemma-4-26b-a4b-q4km", License: "Apache 2.0", MinBuild: 8637, Label: "Gemma 4 26B-A4B (Q4_K_M)", Repo: "unsloth/gemma-4-26B-A4B-it-GGUF",
		Files: []string{"gemma-4-26B-A4B-it-UD-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 18100000000, For: "a large-RAM CPU node, or 16 GB GPUs with RAM offload",
		Notes: "Google MoE, ~4B active per token, Apache 2.0. Strong general model; worth a second opinion in review. Reads images (Vision): the projector file is downloaded with it. Needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 24},
	// Added 2026-11-27 to cover more hardware, from 4 GB machines to 128 GB servers. File names and sizes were read
	// from the Hugging Face file listings (rounded to what the page shows, so Bytes is approximate).
	{ID: "qwen3.5-2b-q4km", License: "Apache 2.0", MinBuild: 7990, Coding: true, Label: "Qwen3.5 2B (Q4_K_M)", Repo: "unsloth/Qwen3.5-2B-GGUF",
		Files: []string{"Qwen3.5-2B-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 1948000000, For: "4 GB machines, Raspberry Pi class boards",
		Notes: "Tiny chat model that reads images (Vision). Fine for quick questions, summaries and small scripts; too small for real multi-file code. The suggested pick on a 4 GB machine. Needs a current llama.cpp build.", Ctx: 8192, MinRAMGB: 3},
	{ID: "qwen3.5-4b-q4km", License: "Apache 2.0", MinBuild: 7990, Coding: true, Label: "Qwen3.5 4B (Q4_K_M)", Repo: "unsloth/Qwen3.5-4B-GGUF",
		Files: []string{"Qwen3.5-4B-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 3412000000, For: "CPU nodes with 6 GB+ RAM, 4 GB GPUs",
		Notes: "Newer than Qwen2.5-Coder 3B and better at following instructions; reads images (Vision). Needs a current llama.cpp build.", Ctx: 8192, MinRAMGB: 6},
	{ID: "gemma-4-e2b-q4km", License: "Apache 2.0", MinBuild: 8637, Label: "Gemma 4 E2B (Q4_K_M)", Repo: "unsloth/gemma-4-E2B-it-GGUF",
		Files: []string{"gemma-4-E2B-it-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 4096000000, For: "laptops and small CPU nodes, 6 GB+",
		Notes: "Google's small on-device model, quick on CPU, Apache 2.0. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 8192, MinRAMGB: 6},
	{ID: "gemma-4-e4b-q4km", License: "Apache 2.0", MinBuild: 8637, Label: "Gemma 4 E4B (Q4_K_M)", Repo: "unsloth/gemma-4-E4B-it-GGUF",
		Files: []string{"gemma-4-E4B-it-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 5970000000, For: "8 GB GPUs and 8 GB+ CPU nodes or Macs",
		Notes: "Bigger sibling of E2B: a good general chat model for 8 GB. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 8192, MinRAMGB: 8},
	{ID: "qwen3.5-9b-q4km", License: "Apache 2.0", MinBuild: 7990, Coding: true, Label: "Qwen3.5 9B (Q4_K_M)", Repo: "unsloth/Qwen3.5-9B-GGUF",
		Files: []string{"Qwen3.5-9B-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 6598000000, For: "8 GB GPUs, 16 GB Macs — default small worker",
		Notes: "Fits fully in an 8 GB card. The strongest coder of this size; replaces Qwen2.5-Coder 7B. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 10},
	{ID: "gemma-4-12b-q4km", License: "Apache 2.0", MinBuild: 8637, PicturesBuild: 9493, Label: "Gemma 4 12B (Q4_K_M)", Repo: "unsloth/gemma-4-12b-it-GGUF",
		Files: []string{"gemma-4-12b-it-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 7295000000, For: "12 GB GPUs, 16 GB Macs",
		Notes: "Dense Google model, Apache 2.0. A different family from Qwen, so a useful second opinion in review. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 10},
	{ID: "qwen3.5-9b-q8", License: "Apache 2.0", MinBuild: 7990, Coding: true, Label: "Qwen3.5 9B (Q8_0)", Repo: "unsloth/Qwen3.5-9B-GGUF",
		Files: []string{"Qwen3.5-9B-Q8_0.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 10448000000, For: "12–16 GB GPUs, higher quality",
		Notes: "The same model as Qwen3.5 9B at near full quality; for a card that has room to spare. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 14},
	{ID: "gpt-oss-20b-mxfp4", License: "Apache 2.0", MinBuild: 6096, Coding: true, Label: "gpt-oss 20B (MXFP4)", Repo: "ggml-org/gpt-oss-20b-GGUF",
		Files: []string{"gpt-oss-20b-MXFP4.gguf"}, Bytes: 12100000000, For: "a 16 GB GPU, or 16 GB+ CPU nodes and Macs",
		Notes: "OpenAI's open model, Apache 2.0. Mixture of experts (~4B active per token), so it is fast even on CPU; fits fully in 16 GB VRAM. Thinks before it answers: a good local planner. Text only.", Ctx: 32768, MinRAMGB: 16},
	{ID: "qwen3.8-27b-q4km", License: "Apache 2.0", MinBuild: 7990, Coding: true, Label: "Qwen3.8 27B (UD-Q4_K_M)", Repo: "unsloth/Qwen3.8-27B-GGUF",
		Files: []string{"Qwen3.8-27B-UD-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 17528000000, For: "24 GB GPUs, or 16 GB GPUs with RAM offload",
		Notes: "Newest dense Qwen (August 2026), the successor to Qwen3.6 27B. Reads images (Vision). New: if your llama.cpp build cannot load it, use Qwen3.6 27B.", Ctx: 16384, MinRAMGB: 24},
	{ID: "gemma-4-31b-q4km", License: "Apache 2.0", MinBuild: 8637, Label: "Gemma 4 31B (Q4_K_M)", Repo: "unsloth/gemma-4-31B-it-GGUF",
		Files: []string{"gemma-4-31B-it-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 19500000000, For: "24 GB GPUs, 32 GB Macs",
		Notes: "Google's largest dense Gemma 4, Apache 2.0. Strong reviewer and writer; slower per token than the MoE models. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 26},
	{ID: "gpt-oss-120b-mxfp4", License: "Apache 2.0", MinBuild: 6096, Coding: true, Label: "gpt-oss 120B (MXFP4)", Repo: "ggml-org/gpt-oss-120b-GGUF",
		Files: []string{"gpt-oss-120b-MXFP4.gguf"}, Bytes: 63400000000, For: "a large-RAM CPU node (80 GB+), or a GPU with lots of RAM",
		Notes: "Mixture of experts (~5B active per token), so usable on many CPU cores. Planner-quality local model, Apache 2.0. Text only.", Ctx: 32768, MinRAMGB: 80},
	{ID: "qwen3.5-122b-a10b-q4km", License: "Apache 2.0", MinBuild: 7990, Coding: true, Label: "Qwen3.5 122B-A10B (Q4_K_M)", Repo: "unsloth/Qwen3.5-122B-A10B-GGUF",
		Files:  []string{"Q4_K_M/Qwen3.5-122B-A10B-Q4_K_M-00001-of-00003.gguf", "Q4_K_M/Qwen3.5-122B-A10B-Q4_K_M-00002-of-00003.gguf", "Q4_K_M/Qwen3.5-122B-A10B-Q4_K_M-00003-of-00003.gguf"},
		MMProj: "mmproj-F16.gguf", Bytes: 77520000000, For: "a CPU server with 96 GB+ RAM",
		Notes: "The biggest model here: ~10B active per token, so slower than the A3B models but stronger. Three files, downloaded together. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 32768, MinRAMGB: 96},
	// DeepSeek V4.1 Flash (the 1017 weights), Unsloth GGUFs, added 2026-12-02 at the owner's request. Needs a llama.cpp
	// build with DeepSeek V4.1 support: Unsloth's guide uses pull request #30817 and extra load arguments (see Notes).
	// Not coding-flagged, so it is never suggested or placed on its own. File names and sizes are from the Hugging Face
	// listing and the guide of that date, not checked against a stock llama.cpp build or on real hardware.
	{ID: "deepseek-v4.1-flash-1017-ud-iq1s", License: "MIT", MinBuild: 11870, Hidden: true, Label: "DeepSeek V4.1 Flash 1017 (UD-IQ1_S, 1-bit)", Repo: "unsloth/DeepSeek-V4.1-Flash-1017-GGUF",
		Files: []string{"UD-IQ1_S/DeepSeek-V4.1-Flash-1017-UD-IQ1_S-00001-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1017-UD-IQ1_S-00002-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1017-UD-IQ1_S-00003-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1017-UD-IQ1_S-00004-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1017-UD-IQ1_S-00005-of-00005.gguf"},
		Bytes: 233000000000, ResidentBytes: 122400000000, NeedsBuild: "llama.cpp PR #30817 (DeepSeek V4.1)", For: "a machine with 128 GB+ RAM and a fast SSD",
		Notes: "552B mixture of experts, MIT, 1M context. 233 GB download; about 122 GB stays in memory, the rest (a lookup table) is read from disk. Needs a llama.cpp build with DeepSeek V4.1 support (Unsloth's guide uses PR #30817) and, in Load, the extra arguments --load-mode mmap --lazy-mode on. Smallest quality (about 83% agreement with the original).", Ctx: 16384, MinRAMGB: 128},
	{ID: "deepseek-v4.1-flash-1017-ud-q2kxl", License: "MIT", MinBuild: 11870, Hidden: true, Label: "DeepSeek V4.1 Flash 1017 (UD-Q2_K_XL, 2-bit)", Repo: "unsloth/DeepSeek-V4.1-Flash-1017-GGUF",
		Files: []string{"UD-Q2_K_XL/DeepSeek-V4.1-Flash-1017-UD-Q2_K_XL-00001-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1017-UD-Q2_K_XL-00002-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1017-UD-Q2_K_XL-00003-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1017-UD-Q2_K_XL-00004-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1017-UD-Q2_K_XL-00005-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1017-UD-Q2_K_XL-00006-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1017-UD-Q2_K_XL-00007-of-00007.gguf"},
		Bytes: 334800000000, ResidentBytes: 199600000000, NeedsBuild: "llama.cpp PR #30817 (DeepSeek V4.1)", For: "a machine with 256 GB RAM (or RAM plus VRAM) and a fast SSD",
		Notes: "552B mixture of experts, MIT, 1M context. The balanced pick: about 91% agreement with the original. 335 GB download; about 200 GB stays in memory, the rest is read from disk. Needs a llama.cpp build with DeepSeek V4.1 support (Unsloth's guide uses PR #30817) and, in Load, the extra arguments --load-mode mmap --lazy-mode on.", Ctx: 16384, MinRAMGB: 208},
	{ID: "deepseek-v4.1-flash-1017-ud-iq3xxs", License: "MIT", MinBuild: 11870, Hidden: true, Label: "DeepSeek V4.1 Flash 1017 (UD-IQ3_XXS, 3-bit)", Repo: "unsloth/DeepSeek-V4.1-Flash-1017-GGUF",
		Files: []string{"UD-IQ3_XXS/DeepSeek-V4.1-Flash-1017-UD-IQ3_XXS-00001-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1017-UD-IQ3_XXS-00002-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1017-UD-IQ3_XXS-00003-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1017-UD-IQ3_XXS-00004-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1017-UD-IQ3_XXS-00005-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1017-UD-IQ3_XXS-00006-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1017-UD-IQ3_XXS-00007-of-00007.gguf"},
		Bytes: 394700000000, ResidentBytes: 233500000000, NeedsBuild: "llama.cpp PR #30817 (DeepSeek V4.1)", For: "a machine with 256 GB+ RAM (a 256 GB Mac Studio, for example) and a fast SSD",
		Notes: "552B mixture of experts, MIT, 1M context. Better quality (about 95% agreement with the original). 395 GB download; about 234 GB stays in memory, the rest is read from disk. Needs a llama.cpp build with DeepSeek V4.1 support (Unsloth's guide uses PR #30817) and, in Load, the extra arguments --load-mode mmap --lazy-mode on.", Ctx: 16384, MinRAMGB: 244},
	// December 2026 additions. Repositories, file names and sizes checked against the Hugging Face API on 2026-12-21; sizes are the files added up (plus the vision projector).
	{ID: "qwen4-35b-a3b-iq2m", License: "Apache 2.0", MinBuild: 10660, Coding: true, Label: "Qwen4 35B-A3B (UD-IQ2_M)", Repo: "unsloth/Qwen4-35B-A3B-GGUF",
		Files: []string{"UD-IQ2_M/Qwen4-35B-A3B-UD-IQ2_M-00001-of-00002.gguf", "UD-IQ2_M/Qwen4-35B-A3B-UD-IQ2_M-00002-of-00002.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 27512277536, For: "a 32 GB machine, or a 24 GB GPU with RAM offload",
		Notes: "Qwen's December 2026 mixture of experts (35B total, ~3B active per token), Apache 2.0, 1M context. The small 2-bit build: fast on CPU, some quality loss. Two files, downloaded together. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 32768, MinRAMGB: 32},
	{ID: "qwen4-35b-a3b-q4km", License: "Apache 2.0", MinBuild: 10660, Coding: true, Label: "Qwen4 35B-A3B (UD-Q4_K_M)", Repo: "unsloth/Qwen4-35B-A3B-GGUF",
		Files: []string{"UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf", "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 36083870240, For: "a 48 GB machine, or a 24 GB GPU with 32 GB+ RAM",
		Notes: "Qwen's December 2026 mixture of experts (35B total, ~3B active per token), Apache 2.0, 1M context. The balanced pick, and a fast coder on CPU or a partly offloaded GPU. Two files, downloaded together. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 32768, MinRAMGB: 40},
	{ID: "nemotron-cascade-3-30b-a3b-q4km", License: "OpenMDW 1.1", MinBuild: 7418, Coding: true, Label: "Nemotron Cascade-3 30B-A3B (Q4_K_M)", Repo: "mradermacher/Nemotron-Labs-Cascade-3-30B-A3B-GGUF",
		Files: []string{"Nemotron-Labs-Cascade-3-30B-A3B.Q4_K_M.gguf"}, Bytes: 24515138016, For: "a 32 GB machine, or a 24 GB GPU",
		Notes: "NVIDIA's December 2026 reasoning model tuned for agentic coding and tool use (30B total, ~3B active), OpenMDW 1.1 license. NVIDIA publishes no GGUF, so this is mradermacher's community quantization of the original weights. Text only. Needs a llama.cpp build with Nemotron-H support.", Ctx: 32768, MinRAMGB: 32},
	{ID: "nemochonk-nano-95b-a7b-iq3xxs", License: "Mistral 5 Ecosystem Open-Weight", MinBuild: 13445, Label: "NemoChonk Nano 95B-A7B Preview (UD-IQ3_XXS)", Repo: "unsloth/NemoChonk-Nano-95B-A7B-Preview-GGUF",
		Files: []string{"NemoChonk-Nano-95B-A7B-Preview-UD-IQ3_XXS.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 44739665920, For: "a machine with 64 GB RAM",
		Notes: "Mistral's NemoChonk Nano preview (95B total, ~7B active per token) under the Mistral 5 ecosystem open-weight license (read it before commercial use). Preview release. The 3-bit build. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 32768, MinRAMGB: 56},
	{ID: "nemochonk-nano-95b-a7b-q4kxl", License: "Mistral 5 Ecosystem Open-Weight", MinBuild: 13445, Label: "NemoChonk Nano 95B-A7B Preview (UD-Q4_K_XL)", Repo: "unsloth/NemoChonk-Nano-95B-A7B-Preview-GGUF",
		Files: []string{"UD-Q4_K_XL/NemoChonk-Nano-95B-A7B-Preview-UD-Q4_K_XL-00001-of-00002.gguf", "UD-Q4_K_XL/NemoChonk-Nano-95B-A7B-Preview-UD-Q4_K_XL-00002-of-00002.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 56722361248, For: "a machine with 80 GB RAM",
		Notes: "Mistral's NemoChonk Nano preview (95B total, ~7B active per token) under the Mistral 5 ecosystem open-weight license (read it before commercial use). Preview release. The 4-bit build; two files, downloaded together. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 32768, MinRAMGB: 70},
	{ID: "inkling-2-mini-q4km", License: "Apache 2.0", MinBuild: 12600, Label: "Inkling 2 Mini (UD-Q4_K_M)", Repo: "unsloth/Inkling-2-Mini-GGUF",
		Files: []string{"Inkling-2-Mini-UD-Q4_K_M.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 17249892768, For: "a 24 GB GPU, or a 24 GB+ CPU node or Mac",
		Notes: "Thinking Machines' Inkling 2 Mini, Apache 2.0, a mixture of experts. Reads images (Vision). New architecture: needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 22},
	{ID: "inkling-2-mini-q8kxl", License: "Apache 2.0", MinBuild: 12600, Label: "Inkling 2 Mini (UD-Q8_K_XL)", Repo: "unsloth/Inkling-2-Mini-GGUF",
		Files: []string{"Inkling-2-Mini-UD-Q8_K_XL.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 23506801056, For: "a 32 GB machine",
		Notes: "Inkling 2 Mini near full quality, Apache 2.0. Reads images (Vision). New architecture: needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 30},
	{ID: "glm-5.3-flash-iq1s", License: "MIT", MinBuild: 11279, Coding: true, Label: "GLM 5.3 Flash (UD-IQ1_S, 1-bit)", Repo: "unsloth/GLM-5.3-Flash-GGUF",
		Files: []string{"UD-IQ1_S/GLM-5.3-Flash-UD-IQ1_S-00001-of-00003.gguf", "UD-IQ1_S/GLM-5.3-Flash-UD-IQ1_S-00002-of-00003.gguf", "UD-IQ1_S/GLM-5.3-Flash-UD-IQ1_S-00003-of-00003.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 94215292384, For: "a machine with 128 GB RAM",
		Notes: "Z.ai's GLM 5.3 Flash (320B total, ~18B active per token), MIT, 1M context. The smallest build: quality is reduced. Three files, downloaded together. Reads images (Vision). New architecture: needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 100},
	{ID: "glm-5.3-flash-iq4xs", License: "MIT", MinBuild: 11279, Coding: true, Label: "GLM 5.3 Flash (UD-IQ4_XS)", Repo: "unsloth/GLM-5.3-Flash-GGUF",
		Files: []string{"UD-IQ4_XS/GLM-5.3-Flash-UD-IQ4_XS-00001-of-00005.gguf", "UD-IQ4_XS/GLM-5.3-Flash-UD-IQ4_XS-00002-of-00005.gguf", "UD-IQ4_XS/GLM-5.3-Flash-UD-IQ4_XS-00003-of-00005.gguf", "UD-IQ4_XS/GLM-5.3-Flash-UD-IQ4_XS-00004-of-00005.gguf", "UD-IQ4_XS/GLM-5.3-Flash-UD-IQ4_XS-00005-of-00005.gguf"}, MMProj: "mmproj-F16.gguf", Bytes: 157950158496, For: "a machine with 192 GB RAM",
		Notes: "Z.ai's GLM 5.3 Flash (320B total, ~18B active per token), MIT, 1M context. A good quality 4-bit build. Five files, downloaded together. Reads images (Vision). New architecture: needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 168},
	{ID: "glm-5.3-iq1s", License: "GLM-5.3", MinBuild: 8036, Coding: true, Label: "GLM 5.3 (UD-IQ1_S, 1-bit)", Repo: "unsloth/GLM-5.3-GGUF",
		Files: []string{"UD-IQ1_S/GLM-5.3-UD-IQ1_S-00001-of-00006.gguf", "UD-IQ1_S/GLM-5.3-UD-IQ1_S-00002-of-00006.gguf", "UD-IQ1_S/GLM-5.3-UD-IQ1_S-00003-of-00006.gguf", "UD-IQ1_S/GLM-5.3-UD-IQ1_S-00004-of-00006.gguf", "UD-IQ1_S/GLM-5.3-UD-IQ1_S-00005-of-00006.gguf", "UD-IQ1_S/GLM-5.3-UD-IQ1_S-00006-of-00006.gguf"}, Bytes: 216715365893, For: "a machine with 256 GB RAM",
		Notes: "Z.ai's flagship GLM 5.3 under the GLM-5.3 license (read it before commercial use). The smallest build: quality is reduced. Six files, downloaded together. Text only. New architecture: needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 216},
	// Muse Glimmer 1.5 and other December 2026 releases. Repositories, file names and sizes read from the Hugging Face API on 2026-12-30.
	{ID: "muse-glimmer-1.5-30b-ud-iq3xxs", License: "Apache 2.0", MinBuild: 10353, PicturesBuild: 13489, Coding: true, Label: "Muse Glimmer 1.5 30B (UD-IQ3_XXS, 3-bit)", Repo: "unsloth/Muse-Glimmer-1.5-30B-GGUF",
		Files: []string{"Muse-Glimmer-1.5-30B-UD-IQ3_XXS.gguf"}, MMProj: "mmproj-Muse-Glimmer-1.5-30B-Q8_0.gguf", Bytes: 15179717952, For: "a 16 GB GPU, or a 24 GB machine",
		Notes: "Meta's Muse Glimmer 1.5 (30B, December 2026), Apache 2.0, 1M context. Reads images (Vision). Needs a current llama.cpp build. The small build, for a 16 GB card: some quality loss.", Ctx: 16384, MinRAMGB: 20},
	{ID: "muse-glimmer-1.5-30b-q4km", License: "Apache 2.0", MinBuild: 10353, PicturesBuild: 13489, Coding: true, Label: "Muse Glimmer 1.5 30B (INT4, Q4_K)", Repo: "meta-models/Muse-Glimmer-1.5-30B-GGUF",
		Files: []string{"Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf"}, MMProj: "mmproj-Muse-Glimmer-1.5-30B-INT4.gguf", Bytes: 17350567200, For: "a 24 GB GPU, a 32 GB Mac, or 16 GB GPUs with RAM offload",
		Notes: "Meta's Muse Glimmer 1.5 (30B, December 2026), Apache 2.0, 1M context. Reads images (Vision). Needs a current llama.cpp build. Meta's own 4-bit build and the one to start with. Dense, so slower per token than the A3B models.", Ctx: 16384, MinRAMGB: 24},
	{ID: "muse-glimmer-1.5-30b-q8", License: "Apache 2.0", MinBuild: 10353, PicturesBuild: 13489, Label: "Muse Glimmer 1.5 30B (Q8_0)", Repo: "unsloth/Muse-Glimmer-1.5-30B-GGUF",
		Files: []string{"Muse-Glimmer-1.5-30B-Q8_0.gguf"}, MMProj: "mmproj-Muse-Glimmer-1.5-30B-Q8_0.gguf", Bytes: 31668280416, For: "a 48 GB machine or GPU",
		Notes: "Meta's Muse Glimmer 1.5 (30B, December 2026), Apache 2.0, 1M context. Reads images (Vision). Needs a current llama.cpp build. Near full quality.", Ctx: 32768, MinRAMGB: 40},
	{ID: "flint-1.1-q4km", License: "Apache 2.0", MinBuild: 11803, Coding: true, Label: "Flint 1.1 40B-A2.5B (Q4_K_M)", Repo: "ggml-org/Flint-v1.1-GGUF",
		Files: []string{"Flint-v1.1-Q4_K_M.gguf"}, Bytes: 23387911136, For: "a 32 GB machine, or a 24 GB GPU",
		Notes: "Recursive's mixture of experts for coding agents (40B total, ~2.5B active per token), Apache 2.0. Text only. New architecture: needs a current llama.cpp build.", Ctx: 32768, MinRAMGB: 32},
	{ID: "flint-1.1-q8", License: "Apache 2.0", MinBuild: 11803, Label: "Flint 1.1 40B-A2.5B (Q8_0)", Repo: "ggml-org/Flint-v1.1-GGUF",
		Files: []string{"Flint-v1.1-Q8_0.gguf"}, Bytes: 42350359520, For: "a 64 GB machine",
		Notes: "Flint 1.1 near full quality, Apache 2.0. Text only. New architecture: needs a current llama.cpp build.", Ctx: 32768, MinRAMGB: 56},
	{ID: "hy4.1-flash-iq2m", License: "Tencent Hy", MinBuild: 12755, Label: "Hy4.1 Flash (IQ2_M, 2-bit)", Repo: "bartowski/Hy4.1-flash-GGUF",
		Files: []string{"Hy4.1-flash-IQ2_M/Hy4.1-flash-IQ2_M-00001-of-00003.gguf", "Hy4.1-flash-IQ2_M/Hy4.1-flash-IQ2_M-00002-of-00003.gguf", "Hy4.1-flash-IQ2_M/Hy4.1-flash-IQ2_M-00003-of-00003.gguf"}, Bytes: 92132435104, For: "a machine with 128 GB RAM",
		Notes: "Tencent's Hy4.1 Flash mixture of experts under the Tencent Hy license (read it before use). The 2-bit build: quality is reduced. Three files, downloaded together. Text only. New architecture: needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 112},
	{ID: "hy4.1-flash-iq4nl", License: "Tencent Hy", MinBuild: 12755, Label: "Hy4.1 Flash (IQ4_NL, 4-bit)", Repo: "bartowski/Hy4.1-flash-GGUF",
		Files: []string{"Hy4.1-flash-IQ4_NL/Hy4.1-flash-IQ4_NL-00001-of-00004.gguf", "Hy4.1-flash-IQ4_NL/Hy4.1-flash-IQ4_NL-00002-of-00004.gguf", "Hy4.1-flash-IQ4_NL/Hy4.1-flash-IQ4_NL-00003-of-00004.gguf", "Hy4.1-flash-IQ4_NL/Hy4.1-flash-IQ4_NL-00004-of-00004.gguf"}, Bytes: 133868356896, For: "a machine with 192 GB RAM",
		Notes: "Tencent's Hy4.1 Flash mixture of experts under the Tencent Hy license (read it before use). A 4-bit build in four files, downloaded together. Text only. New architecture: needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 160},
	{ID: "nemochonk-flash-422b-a24b-q2k", License: "Mistral 5 Ecosystem Open-Weight", MinBuild: 13445, Label: "NemoChonk Flash 422B-A24B Preview (Q2_K)", Repo: "ggml-org/NemoChonk-Flash-422B-A24B-Preview-GGUF",
		Files: []string{"NemoChonk-Flash-422B-A24B-Preview-Q2_K-00001-of-00003.gguf", "NemoChonk-Flash-422B-A24B-Preview-Q2_K-00002-of-00003.gguf", "NemoChonk-Flash-422B-A24B-Preview-Q2_K-00003-of-00003.gguf"}, MMProj: "mmproj-NemoChonk-Flash-422B-A24B-Preview-Q8_0.gguf", Bytes: 193979513920, For: "a machine with 256 GB RAM",
		Notes: "Mistral's NemoChonk Flash preview (422B total, ~24B active per token) under the Mistral 5 ecosystem open-weight license (read it before commercial use). The 2-bit build; three files, downloaded together. Reads images (Vision). Needs a current llama.cpp build.", Ctx: 16384, MinRAMGB: 216},
	{ID: "deepseek-v4.1-flash-1214-ud-iq1s", License: "MIT", MinBuild: 11870, Label: "DeepSeek V4.1 Flash 1214 (UD-IQ1_S, 1-bit)", Repo: "unsloth/DeepSeek-V4.1-Flash-1214-GGUF",
		Files: []string{"UD-IQ1_S/DeepSeek-V4.1-Flash-1214-UD-IQ1_S-00001-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1214-UD-IQ1_S-00002-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1214-UD-IQ1_S-00003-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1214-UD-IQ1_S-00004-of-00005.gguf", "UD-IQ1_S/DeepSeek-V4.1-Flash-1214-UD-IQ1_S-00005-of-00005.gguf"}, Bytes: 232979612925, ResidentBytes: 122400000000, For: "a machine with 128 GB+ RAM and a fast SSD",
		Notes: "552B mixture of experts, MIT, 1M context. The December 14 weights, newer than 1017. 233 GB download; about 122 GB stays in memory, the rest (a lookup table) is read from disk. Smallest quality. In Load, add the extra arguments --load-mode mmap --lazy-mode on.", Ctx: 16384, MinRAMGB: 128},
	{ID: "deepseek-v4.1-flash-1214-ud-q2kxl", License: "MIT", MinBuild: 11870, Label: "DeepSeek V4.1 Flash 1214 (UD-Q2_K_XL, 2-bit)", Repo: "unsloth/DeepSeek-V4.1-Flash-1214-GGUF",
		Files: []string{"UD-Q2_K_XL/DeepSeek-V4.1-Flash-1214-UD-Q2_K_XL-00001-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1214-UD-Q2_K_XL-00002-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1214-UD-Q2_K_XL-00003-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1214-UD-Q2_K_XL-00004-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1214-UD-Q2_K_XL-00005-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1214-UD-Q2_K_XL-00006-of-00007.gguf", "UD-Q2_K_XL/DeepSeek-V4.1-Flash-1214-UD-Q2_K_XL-00007-of-00007.gguf"}, Bytes: 334793555357, ResidentBytes: 199600000000, For: "a machine with 256 GB RAM (or RAM plus VRAM) and a fast SSD",
		Notes: "552B mixture of experts, MIT, 1M context. The December 14 weights, newer than 1017. The balanced pick. 335 GB download; about 200 GB stays in memory, the rest is read from disk. In Load, add the extra arguments --load-mode mmap --lazy-mode on.", Ctx: 16384, MinRAMGB: 208},
	{ID: "deepseek-v4.1-flash-1214-ud-iq3xxs", License: "MIT", MinBuild: 11870, Label: "DeepSeek V4.1 Flash 1214 (UD-IQ3_XXS, 3-bit)", Repo: "unsloth/DeepSeek-V4.1-Flash-1214-GGUF",
		Files: []string{"UD-IQ3_XXS/DeepSeek-V4.1-Flash-1214-UD-IQ3_XXS-00001-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1214-UD-IQ3_XXS-00002-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1214-UD-IQ3_XXS-00003-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1214-UD-IQ3_XXS-00004-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1214-UD-IQ3_XXS-00005-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1214-UD-IQ3_XXS-00006-of-00007.gguf", "UD-IQ3_XXS/DeepSeek-V4.1-Flash-1214-UD-IQ3_XXS-00007-of-00007.gguf"}, Bytes: 394736610849, ResidentBytes: 233500000000, For: "a machine with 256 GB+ RAM (a 256 GB Mac Studio, for example) and a fast SSD",
		Notes: "552B mixture of experts, MIT, 1M context. The December 14 weights, newer than 1017. Better quality. 395 GB download; about 234 GB stays in memory, the rest is read from disk. In Load, add the extra arguments --load-mode mmap --lazy-mode on.", Ctx: 16384, MinRAMGB: 244},
	// Speech to text (dictation and audio files, speech.go): a small model with an audio projector, run on a node's CPU
	// beside the chat model. File names are from the Hugging Face listing (ggml-org/Qwen3-ASR-0.6B-GGUF); sizes are the two files added up.
	{ID: "qwen3-asr-0.6b-q8", License: "Apache 2.0", MinBuild: 8769, Speech: true, Label: "Qwen3-ASR 0.6B (Q8_0)", Repo: "ggml-org/Qwen3-ASR-0.6B-GGUF",
		Files: []string{"Qwen3-ASR-0.6B-Q8_0.gguf"}, MMProj: "mmproj-Qwen3-ASR-0.6B-Q8_0.gguf", Bytes: 1019000000, For: "speech to text: dictation and audio files",
		Notes: "Turns speech into text for the microphone button and for audio files attached to a chat. Small, runs on any node's CPU, many languages. Not a chat model.", Ctx: 4096, MinRAMGB: 2},
	// Reranker (search, rerank.go): a small model that re-scores the best search results against the question, on a node's CPU.
	// The repository and file name are from the Hugging Face listing for ggml-org but not checked from the build box.
	{ID: "qwen3-reranker-0.6b-q8", License: "Apache 2.0", Rerank: true, Label: "Qwen3-Reranker 0.6B (Q8_0)", Repo: "ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF",
		Files: []string{"qwen3-reranker-0.6b-q8_0.gguf"}, Bytes: 640000000, For: "better search results in documents, Artifacts and research",
		Notes: "Re-orders the best search results by how well they answer the question, before the chat model reads them. Small, runs on any node's CPU. Used by itself once it is in the library and a node has it; not a chat model.", Ctx: 4096, MinRAMGB: 2},
	// Decision model (project chat routing, decide.go): scores a short list of answers instead of writing text, on a
	// node's CPU. Served by llama-server's /v1/systemone, which needs llama.cpp b13209 or newer. File name and size
	// checked against the Hugging Face listing on 2026-12-21.
	{ID: "nemotron-3.5-decision-8b-q4", License: "Apache 2.0", MinBuild: 7216, Decision: true, Label: "Nemotron 3.5 Decision 8B (Q4_K_M)", Repo: "ggml-org/NVIDIA-Nemotron-3.5-Decision-8B-GGUF",
		Files: []string{"NVIDIA-Nemotron-3.5-Decision-8B-Q4_K_M.gguf"}, Bytes: 5765711136, For: "routing project chat messages to the right thread",
		Notes: "Checks where each message in a project chat belongs (an existing thread, a new thread, a new task or a plain answer) while the chat model writes, and corrects the chat model when it is sure. Runs on a node's CPU; needs llama.cpp b13209 or newer. Used by itself once it is in the library; not a chat model.", Ctx: 4096, MinRAMGB: 10},
	// Embedding models: small, run on the CPU of any node with llama.cpp, used by /v1/embeddings and knowledge bases.
	// File names and sizes are from the Hugging Face listings but not checked from the build box (it cannot reach Hugging Face).
	{ID: "nomic-embed-text-v1.5-q8", License: "Apache 2.0", Embedding: true, Label: "Nomic Embed Text v1.5 (Q8_0)", Repo: "nomic-ai/nomic-embed-text-v1.5-GGUF",
		Files: []string{"nomic-embed-text-v1.5.Q8_0.gguf"}, Bytes: 146146432, For: "embeddings and search (default)",
		Notes: "Small and fast on any CPU, English, 768 dimensions. The default for /v1/embeddings and knowledge bases.", Ctx: 2048, MinRAMGB: 2},
	{ID: "qwen3-embedding-0.6b-q8", License: "Apache 2.0", Embedding: true, Label: "Qwen3 Embedding 0.6B (Q8_0)", Repo: "Qwen/Qwen3-Embedding-0.6B-GGUF",
		Files: []string{"Qwen3-Embedding-0.6B-Q8_0.gguf"}, Bytes: 639153152, For: "embeddings and search, many languages",
		Notes: "Better on other languages and code than Nomic, about four times the size. 1024 dimensions.", Ctx: 2048, MinRAMGB: 4},
	{ID: "qwen3-embedding-4b-q8", License: "Apache 2.0", Embedding: true, Label: "Qwen3 Embedding 4B (Q8_0)", Repo: "Qwen/Qwen3-Embedding-4B-GGUF",
		Files: []string{"Qwen3-Embedding-4B-Q8_0.gguf"}, Bytes: 4280000000, For: "embeddings and search, best quality",
		Notes: "Larger Qwen3 embedding model for nodes with RAM to spare: better search results, slower to index. 2560 dimensions.", Ctx: 2048, MinRAMGB: 8},
	{ID: "qwen3-embedding-8b-q8", License: "Apache 2.0", Embedding: true, Label: "Qwen3 Embedding 8B (Q8_0)", Repo: "Qwen/Qwen3-Embedding-8B-GGUF",
		Files: []string{"Qwen3-Embedding-8B-Q8_0.gguf"}, Bytes: 8050000000, For: "embeddings and search, top quality",
		Notes: "The largest Qwen3 embedding model, Apache 2.0: the best search results of the set, slowest to index. Up to 4096 dimensions, 32k context.", Ctx: 2048, MinRAMGB: 16},
	// Nemotron 3.5 Super VL: sizes and shard names read from the Hugging Face file tree on 2026-12-02.
	{ID: "nemotron-3.5-super-vl-ud-q3kxl", License: "OpenMDW 1.1", MinBuild: 7418, PicturesBuild: 11669, Label: "NVIDIA Nemotron 3.5 Super VL 120B-A12B (UD-Q3_K_XL)", Repo: "unsloth/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-GGUF",
		Files: []string{"UD-Q3_K_XL/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-UD-Q3_K_XL-00001-of-00003.gguf", "UD-Q3_K_XL/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-UD-Q3_K_XL-00002-of-00003.gguf", "UD-Q3_K_XL/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-UD-Q3_K_XL-00003-of-00003.gguf"}, MMProj: "mmproj-BF16.gguf",
		Bytes: 67530000000, NeedsBuild: "recent llama.cpp main (Nemotron 3.5 Super VL)", For: "a machine with 96 GB+ RAM (or RAM plus VRAM)",
		Notes: "120B mixture of experts with 12B active, reads images and video, 1M context, OpenMDW license. 68 GB download including the vision projector. Unsloth's guide builds llama.cpp from main without naming a pull request, so check that the llama.cpp build on the node knows the model before loading. Video needs ffmpeg on the node.", Ctx: 16384, MinRAMGB: 96},
	{ID: "nemotron-3.5-super-vl-ud-q4kxl", License: "OpenMDW 1.1", MinBuild: 7418, PicturesBuild: 11669, Label: "NVIDIA Nemotron 3.5 Super VL 120B-A12B (UD-Q4_K_XL)", Repo: "unsloth/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-GGUF",
		Files: []string{"UD-Q4_K_XL/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-UD-Q4_K_XL-00001-of-00003.gguf", "UD-Q4_K_XL/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-UD-Q4_K_XL-00002-of-00003.gguf", "UD-Q4_K_XL/NVIDIA-Nemotron-3.5-Super-VL-120B-A12B-UD-Q4_K_XL-00003-of-00003.gguf"}, MMProj: "mmproj-BF16.gguf",
		Bytes: 88630000000, NeedsBuild: "recent llama.cpp main (Nemotron 3.5 Super VL)", For: "a machine with 128 GB RAM (or RAM plus VRAM)",
		Notes: "The better-quality pick of the same model. 89 GB download including the vision projector. Same llama.cpp requirement as the 3-bit one.", Ctx: 16384, MinRAMGB: 128},
}

// isEmbeddingName says whether a library model is an embedding model: the catalog says so, or its name does.
func isEmbeddingName(name string) bool {
	if ce := catalogEntry(name); ce != nil {
		return ce.Embedding
	}
	l := strings.ToLower(name)
	return strings.Contains(l, "embed") || strings.HasPrefix(l, "bge-") || strings.HasPrefix(l, "gte-") || strings.HasPrefix(l, "e5-")
}

// isSpeechName says whether a library model is a speech-to-text model: the catalog says so, or its name does.
func isSpeechName(name string) bool {
	if ce := catalogEntry(name); ce != nil {
		return ce.Speech
	}
	l := strings.ToLower(name)
	return strings.Contains(l, "-asr") || strings.Contains(l, "whisper")
}

// isRerankName says whether a library model is a reranker: the catalog says so, or its name does.
func isRerankName(name string) bool {
	if ce := catalogEntry(name); ce != nil {
		return ce.Rerank
	}
	return strings.Contains(strings.ToLower(name), "rerank")
}

// isDecisionName says whether a library model is a decision model: the catalog says so, or its name does.
func isDecisionName(name string) bool {
	if ce := catalogEntry(name); ce != nil {
		return ce.Decision
	}
	return strings.Contains(strings.ToLower(name), "decision")
}

// isAuxName is true for models that are neither chat nor task models: embedding, speech, reranker, decision and picture models.
func isAuxName(name string) bool {
	return isEmbeddingName(name) || isSpeechName(name) || isRerankName(name) || isDecisionName(name) || isPictureName(name)
}

// The types a person can give a model that is not in the catalog. "" means: go by the name.
const (
	kindChat      = "chat"
	kindEmbedding = "embedding"
	kindRerank    = "rerank"
	kindSpeech    = "speech"
	kindDecision  = "decision"
	kindPicture   = "picture" // never chosen by a person: only the models of imageCatalog (picture_models.go)
)

func validKind(k string) bool {
	switch k {
	case "", kindChat, kindEmbedding, kindRerank, kindSpeech, kindDecision:
		return true
	}
	return false
}

const msgBadKind = "the type must be chat, embedding, rerank, speech or decision"

// nameKind is the type the catalog or, failing that, the name gives a model.
func nameKind(name string) string {
	switch {
	case isPictureName(name):
		return kindPicture
	case isEmbeddingName(name):
		return kindEmbedding
	case isSpeechName(name):
		return kindSpeech
	case isRerankName(name):
		return kindRerank
	case isDecisionName(name):
		return kindDecision
	}
	return kindChat
}

// kind is the model's type: the one a person chose, else the guess. A catalog model is what the catalog says.
func (m *ModelRec) kind() string {
	if m.Source == sourcePicture { // also one that this version no longer lists
		return kindPicture
	}
	if m.Kind != "" && catalogEntry(m.Name) == nil {
		return m.Kind
	}
	return nameKind(m.Name)
}

// setKindFlags fills in what the web UI and the saved record say about the type.
func (m *ModelRec) setKindFlags() {
	k := m.kind()
	m.Embedding, m.Speech, m.Rerank, m.Decision, m.Picture = k == kindEmbedding, k == kindSpeech, k == kindRerank, k == kindDecision, k == kindPicture
}

type ModelRec struct {
	Name       string      `json:"name"`
	Label      string      `json:"label"`
	Repo       string      `json:"repo"`
	HFFiles    []string    `json:"hf_files"`
	HFRepos    []string    `json:"hf_repos,omitempty"` // a picture model: the repository of each of HFFiles, in place of Repo
	Files      []ModelFile `json:"files"`
	Ctx        int         `json:"ctx"`
	Storage    string      `json:"storage"` // "controller" (stored here, copied to nodes) or "direct" (nodes download from Hugging Face)
	Status     string      `json:"status"`  // resolving | downloading | ready | failed
	BytesDone  int64       `json:"bytes_done"`
	BytesTotal int64       `json:"bytes_total"`
	Error      string      `json:"error,omitempty"`
	Kind       string      `json:"kind,omitempty"`       // the type a person chose (kind*); empty = guessed from the name
	KindGuess  string      `json:"kind_guess,omitempty"` // filled in for the UI
	Vision     bool        `json:"vision"`               // has a vision projector (mmproj) file, so it can read images
	Speech     bool        `json:"speech,omitempty"`     // a speech-to-text model (speech.go): kept out of chat and task model choices
	Rerank     bool        `json:"rerank,omitempty"`     // a reranker (rerank.go): kept out of chat and task model choices
	Decision   bool        `json:"decision,omitempty"`   // a decision model (decide.go): kept out of chat and task model choices
	Embedding  bool        `json:"embedding,omitempty"`  // an embedding model (embed.go): kept out of chat and task model choices
	Picture    bool        `json:"picture,omitempty"`    // a picture or video model (picture_models.go): kept out of chat and task model choices
	Added      time.Time   `json:"added"`
	Tier       string      `json:"tier,omitempty"`       // small | medium | large; empty = guessed from the name
	TierGuess  string      `json:"tier_guess,omitempty"` // filled in for the UI
	Shape      *ModelShape `json:"shape,omitempty"`      // from the GGUF header, for the context-size estimate
	Check      *ModelCheck `json:"check,omitempty"`      // the last background check of its files (model_check.go)
	meter      *dlMeter    // of the running download (model_speed.go)
	// Format is "" (GGUF files, run by llama.cpp) or "hf" (a Hugging Face folder: config, tokenizer,
	// safetensors), which only a node with vLLM installed can load (controller_vllm.go).
	Format   string   `json:"format,omitempty"`
	MaxCtx   int      `json:"max_ctx,omitempty"`  // folder models: the longest context the model's config allows; a load never asks vLLM for more
	Sampling *Sampler `json:"sampling,omitempty"` // admin-set sampler defaults for this model (model_sampler.go)
	// Where a controller-stored model came from when it is not Hugging Face (model_url.go, model_upload.go):
	// "url" (downloaded from SourceURLs, one per file) or "upload" (sent from the browser). Both have no Repo.
	// Pinned models are never removed from a node by the automatic clean-up (disk full, a node's storage
	// limit). Only a person pins: the Pin button, or adopting files found on a disk (which may be the only
	// copy). PinnedAt is when; a record that says pinned without it was pinned by an older version's rule
	// (everything added by hand, and every older record), not by a person, and loads as unpinned.
	Pinned   bool       `json:"pinned"`
	PinnedAt *time.Time `json:"pinned_at,omitempty"`
	// LoadManually is an admin's choice whether only a person may load the model; nil goes by its name (model_manual.go).
	LoadManually *bool    `json:"load_manually,omitempty"`
	ManualOnly   bool     `json:"manual_only,omitempty"` // filled in for the UI: what holds now
	Source       string   `json:"source,omitempty"`
	SourceURLs   []string `json:"source_urls,omitempty"`
	WantSHA      string   `json:"want_sha256,omitempty"` // optional SHA-256 the user gave for a single-file URL download
	AllowLocal   bool     `json:"allow_local,omitempty"` // the URL may name an address on the local network
	// Source "share": the files stay in a network folder (model_share.go): Share is its ID in the settings,
	// ShareDir the model's folder inside it ("/" separators). Offline is set while that folder does not answer.
	Share    string `json:"share,omitempty"`
	ShareDir string `json:"share_dir,omitempty"`
	Offline  bool   `json:"offline,omitempty"`
	// ResumeOnStart is set on a running download when the controller restarts on purpose (an update, a
	// rollback, a service stop): the download continues by itself once the controller is back. A download cut
	// off by a crash has no mark and waits for Resume, as before.
	ResumeOnStart bool `json:"resume_on_start,omitempty"`
	// CheckCopies is set on a model a person adds: a copy that a node still has under this name may be of another file,
	// from a model removed earlier, and is then replaced before a load (model_other_copy.go).
	CheckCopies bool `json:"check_copies,omitempty"`
	// Stale lists files the next download deletes first: they belong to the failed record this one replaced (staleFiles).
	Stale []string `json:"stale,omitempty"`
	// WasDirect is set while a model that nodes could already use is downloaded to the controller as well (Store on
	// controller): when that fails for good, the model goes back to what it was (storeFailedLocked).
	WasDirect bool `json:"was_direct,omitempty"`
	// WaitNet is set on a failed download or look-up that could not reach its server: it starts again by itself once
	// the server answers (net_retry.go).
	WaitNet    bool      `json:"wait_net,omitempty"`
	netTries   int       // starts by netRetryLoop since a person last asked, or since it last got through
	netNext    time.Time // not started again before this
	cancel     context.CancelFunc
	gen        int               // bumped by every start, so a cancelled run cannot change the record of a newer one
	running    chan struct{}     // closed when the latest run's goroutine has exited
	uploading  bool              // a chunk is being written (model_upload.go)
	lastChunk  time.Time         // when the last upload chunk arrived (restart_hold.go)
	checkTried time.Time         // when this run of the controller last started its file check (model_check.go)
	readyAt    time.Time         // when this run of the controller made it ready; a network folder scan that began earlier is not held against it (model_share.go)
	hashers    map[int]*upHasher // running SHA-256 of each upload file, fed while it is written
	Hashing    bool              `json:"hashing,omitempty"` // an uploaded file is being checked (model_upload.go); not kept across restarts
}

// hasVision reports whether the model comes with a vision projector file.
func (m *ModelRec) hasVision() bool {
	if m.kind() == kindSpeech {
		return false // its projector is an audio one
	}
	for _, f := range m.HFFiles {
		if isMMProj(f) {
			return true
		}
	}
	return false
}

func (c *Controller) modelsStoreDir() string { return filepath.Join(c.dataDir, "models") }

func (c *Controller) loadModels() {
	c.models = map[string]*ModelRec{}
	// Made now, not at the first download: free space is measured on this folder, and a folder that is not
	// there yet read as "0 B free" in the setup wizard and on the Models page of a new controller.
	if err := os.MkdirAll(c.modelsStoreDir(), 0o700); err != nil {
		log.Printf("models folder: %v", err)
	}
	entries, _ := os.ReadDir(c.modelsStoreDir())
	for _, e := range entries {
		if strings.Contains(e.Name(), modelTrashMark) { // a removed model whose files were not all deleted before a restart
			go os.RemoveAll(filepath.Join(c.modelsStoreDir(), e.Name()))
			continue
		}
		var m ModelRec
		rec := filepath.Join(c.modelsStoreDir(), e.Name(), "model.json")
		if err := c.loadItem(func() string { return "model " + e.Name() }, rec, func(b []byte) error {
			m = ModelRec{}
			if err := json.Unmarshal(b, &m); err != nil {
				return err
			}
			if m.Name != e.Name() {
				return fmt.Errorf("it belongs to %q", m.Name)
			}
			return nil
		}); err != nil {
			if e.IsDir() && !errors.Is(err, os.ErrNotExist) {
				c.noteLost("model "+e.Name(), rec, err, "Add the model again on the Models page.")
				os.Remove(rec + ".bak")
				os.Remove(rec) // kept as .bad: without a record the Models page offers to take over the files that are there
			}
			continue
		}
		if m.PinnedAt == nil {
			m.Pinned = false // not pinned by a person (see ModelRec.Pinned)
		}
		if m.Storage == "" {
			m.Storage = "controller"
		}
		if !modelFilesInside(m.Files) || slices.ContainsFunc(m.HFFiles, func(p string) bool { return !modelFileInside(p) }) {
			// Never written by Outpost itself since the file lists are checked as they arrive. The record
			// stays listed, without its files, so it can be removed on the Models page.
			log.Printf("model %s: its saved file list leads outside its folder; not used", m.Name)
			m.Files, m.HFFiles, m.Status, m.WaitNet, m.Repo = nil, nil, "failed", false, "" // nothing left that Retry could work from
			m.Error = "the saved file list of this model is damaged; remove the model and add it again"
		}
		m.fillPictureRepos()
		resume := m.ResumeOnStart
		m.ResumeOnStart = false // the mark is for this start only (markDownloadsForResume)
		if m.Status == "downloading" && m.Storage != "direct" && resume {
			m.Status, m.Error = "paused", "" // resumed below, once every record is loaded
			mp := &m
			defer func() { go c.resumeAfterRestart(mp) }() // after resumeDelay, and not in safe mode
		} else if m.Status == "downloading" && m.Storage != "direct" {
			m.Status, m.Error = "paused", "stopped by a controller restart; click Resume to continue"
		} else if m.Status == "resolving" { // only sizes and checksums were being looked up
			m.Status, m.Error, m.WaitNet = "failed", "interrupted by a controller restart. "+waitNetNote, true
		} else if m.Status == "downloading" {
			m.Status, m.Error = "failed", "interrupted by a controller restart; click Retry to resume"
		}
		if m.Storage != "direct" && m.Share == "" && m.Status == "ready" && len(m.Files) > 0 && !modelFilesPresent(filepath.Join(c.modelsStoreDir(), e.Name()), m.Files) {
			// A model record restored from a backup (the files are not in a normal backup) or files deleted by hand.
			m.Status, m.Error = "failed", "the model files are missing on the controller; click Retry to download them again"
			if m.Source == "upload" {
				m.Error = "the model files are missing on the controller; upload them again"
			}
		}
		m.Hashing = false
		m.Vision = m.hasVision()
		m.setKindFlags()
		c.models[m.Name] = &m
		// Started once the loop is done (defer): they read c.models, which this loop writes without c.mu.
		if mp := c.models[m.Name]; m.Status == "ready" && m.Shape.NeedsHeaderRefresh() {
			defer func() { go c.fillModelShape(mp) }() // models added before the header was read; it checks the files too
		} else if modelCheckBackground && modelNeedsCheck(mp) {
			defer func() { go c.checkModelFiles(mp) }() // models added before the file check, or checked by older rules
		}
		if m.Status == "uploading" && m.Source == "share" {
			mp := c.models[m.Name]
			defer func() { go c.checkShareModel(mp) }() // the check was cut short by the restart
		} else if m.Status == "uploading" && (m.Source == "upload" || m.Source == "disk") {
			mp := c.models[m.Name]
			for _, f := range m.Files {
				trimPart(filepath.Join(c.modelsStoreDir(), e.Name(), filepath.FromSlash(f.Path)+".part"))
			}
			defer func() { go c.finishUploadProgress(mp, mp.Name) }() // files that were whole when the controller stopped still need their checksums
		}
	}
}

func (c *Controller) modelRecordPath(name string) string {
	return filepath.Join(c.modelsStoreDir(), name, "model.json")
}

// saveModelLocked saves the record of a model that is in the library (a removed one would get its folder back). A caller
// that answers a person, or deletes files that the record named, waits with modelSavedNow. c.mu must be held.
func (c *Controller) saveModelLocked(m *ModelRec) {
	m.Vision = m.hasVision()
	m.setKindFlags()
	p, how := c.modelRecordPath(m.Name), keepBackup
	if os.MkdirAll(filepath.Dir(p), 0o755) != nil {
		how = keepInFolder // tried again with the file. Not otherwise: a late write must not bring a removed model's folder back
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	c.files.write(p, b, 0o644, how)
}

var splitPartRe = regexp.MustCompile(`-\d{5}-of-\d{5}$`)

func modelNameFromFile(file string) string {
	n := strings.TrimSuffix(path.Base(file), ".gguf")
	n = splitPartRe.ReplaceAllString(n, "")
	n = strings.ToLower(n)
	var b strings.Builder
	for _, r := range n {
		if r == '_' || r == '-' || r == '.' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}

// hfBase is Hugging Face's address (a variable so tests can use a local stand-in).
var hfBaseV atomic.Value // string; read through hfBase()

func hfBase() string {
	if v, ok := hfBaseV.Load().(string); ok && v != "" {
		return v
	}
	return "https://huggingface.co"
}

func setHFBase(u string) { hfBaseV.Store(u) }

var hfRepoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func (c *Controller) handleAddModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CatalogID string   `json:"catalog_id"`
		Format    string   `json:"format"` // "hf": a Hugging Face folder model for vLLM, given by repo alone (controller_vllm.go)
		Repo      string   `json:"repo"`
		Files     []string `json:"files"`
		MMProj    string   `json:"mmproj"` // optional vision projector file of a custom repo
		Name      string   `json:"name"`
		Kind      string   `json:"kind"`    // the type of a model that is not in the catalog (kind*); empty: by its name
		Storage   string   `json:"storage"` // "direct" (default) or "controller"
		// Download from URL (model_url.go): a direct link to a .gguf file, stored on the controller.
		URL        string `json:"url"`
		SHA256     string `json:"sha256"`      // optional, single-file URLs only
		AllowLocal bool   `json:"allow_local"` // the address may be on the local network
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if !validKind(req.Kind) {
		writeJSON(w, 400, map[string]string{"error": msgBadKind})
		return
	}
	m := &ModelRec{Added: time.Now(), Ctx: 8192, Storage: "direct"}
	if req.Storage == "controller" {
		m.Storage = "controller"
	}
	if req.Format == modelFormatHF {
		repo := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(req.Repo), "https://huggingface.co/"), "huggingface.co/"), "/")
		if !hfRepoRe.MatchString(repo) {
			writeJSON(w, 400, map[string]string{"error": "give a Hugging Face repo like owner/name"})
			return
		}
		if !c.anyNodeHasVLLM() {
			writeJSON(w, 409, map[string]string{"error": "no node has vLLM installed yet; install it on a node first, from the node's details"})
			return
		}
		// Nodes download the folder themselves; a copy on the controller would be of no use to llama.cpp nodes.
		m.Format, m.Storage, m.Repo, m.Label = modelFormatHF, "direct", repo, repo
		m.Name = req.Name
		if m.Name == "" {
			m.Name = strings.ToLower(repo[strings.Index(repo, "/")+1:])
		}
	} else if req.Format != "" {
		writeJSON(w, 400, map[string]string{"error": "unknown model format: Outpost takes GGUF files, or Hugging Face folders for vLLM"})
		return
	} else if req.URL != "" {
		if err := c.prepareURLModel(r.Context(), m, req.URL, req.SHA256, req.Name, req.AllowLocal); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	} else if req.CatalogID != "" {
		var ce *CatalogEntry
		cat := catalogNow()
		for i := range cat {
			if cat[i].ID == req.CatalogID {
				ce = &cat[i]
			}
		}
		if ce == nil {
			writeJSON(w, 400, map[string]string{"error": "that model is no longer in the catalog: reload the page and pick another"})
			return
		}
		m.Name, m.Label, m.Repo, m.Ctx = ce.ID, ce.Label, ce.Repo, ce.Ctx
		m.HFFiles = append([]string{}, ce.Files...)
		if ce.MMProj != "" {
			m.HFFiles = append(m.HFFiles, ce.MMProj)
		}
	} else {
		if !hfRepoRe.MatchString(req.Repo) || len(req.Files) == 0 {
			writeJSON(w, 400, map[string]string{"error": "give a Hugging Face repo (owner/name) and at least one .gguf file"})
			return
		}
		for _, f := range req.Files {
			if !strings.HasSuffix(f, ".gguf") || strings.Contains(f, "..") || strings.HasPrefix(f, "/") {
				writeJSON(w, 400, map[string]string{"error": "files must be .gguf paths inside the repo"})
				return
			}
		}
		sort.Strings(req.Files)
		m.Repo, m.HFFiles = req.Repo, req.Files
		if req.MMProj != "" {
			if !isMMProj(req.MMProj) || !strings.HasSuffix(req.MMProj, ".gguf") || strings.Contains(req.MMProj, "..") || strings.HasPrefix(req.MMProj, "/") {
				writeJSON(w, 400, map[string]string{"error": "the vision projector must be an mmproj .gguf path inside the repo"})
				return
			}
			m.HFFiles = append(m.HFFiles, req.MMProj)
		}
		local := make([]string, len(m.HFFiles)) // they are kept in one folder, without the repo's own
		for i, f := range m.HFFiles {
			local[i] = path.Base(f)
		}
		if msg := caseCollision(local); msg != "" {
			writeJSON(w, 400, map[string]string{"error": msg})
			return
		}
		m.Name = req.Name
		if m.Name == "" {
			m.Name = modelNameFromFile(req.Files[0])
		}
		m.Label = req.Repo + " · " + path.Base(req.Files[0])
	}
	if !validName(m.Name) {
		writeJSON(w, 400, map[string]string{"error": "that model name cannot be used: use letters, digits, dots, dashes and underscores"})
		return
	}
	if req.CatalogID == "" && m.Format == "" {
		m.Kind = req.Kind
		m.setKindFlags() // before the download starts: a speech model's projector is no picture reader
	}
	c.mu.Lock()
	if twin := c.modelTwinLocked(m.Name); twin != "" {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": twinError(twin)})
		return
	}
	if old, ok := c.models[m.Name]; ok && old.Status != "failed" {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "that model is already in the library"})
		return
	}
	if old := c.models[m.Name]; old != nil {
		m.Stale = staleFiles(old, m)
	}
	m.CheckCopies = m.Format == ""
	c.placeDownloadLocked(m) // a network folder marked for downloads (model_share.go)
	c.models[m.Name] = m
	c.startModelWorkLocked(m)
	b, _ := json.Marshal(m) // under the lock: the work just started changes the record
	c.mu.Unlock()
	c.modelSavedNow(m.Name)
	writeJSON(w, 200, json.RawMessage(b))
}

// modelTwinLocked is the name of a model in the library that differs from name only in capitals, when name itself is
// not in it: on a Windows or macOS controller the two would share one folder. Two that are there already both stay.
// c.mu must be held.
func (c *Controller) modelTwinLocked(name string) string {
	if c.models[name] != nil {
		return ""
	}
	for other := range c.models {
		if strings.EqualFold(other, name) {
			return other
		}
	}
	return ""
}

func twinError(twin string) string {
	return "a model called " + twin + " is already in the library, and names that differ only in capitals are not allowed: give this one another name"
}

// staleFiles lists the files of m that must not go on from what old, the failed record it replaces, left in the
// folder: the same name, but not known to be the same file. A new key in an address does not make it another file.
func staleFiles(old, m *ModelRec) []string {
	from := func(r *ModelRec, i int) string {
		if i < len(r.SourceURLs) {
			u, _, _ := strings.Cut(r.SourceURLs[i], "?")
			return u
		}
		return r.repoOf(i) + " " + r.HFFiles[i]
	}
	var out []string
	for i, f := range m.HFFiles {
		name := path.Base(f)
		j := slices.IndexFunc(old.HFFiles, func(o string) bool { return path.Base(o) == name })
		if j < 0 || from(old, j) != from(m, i) || slices.Contains(old.Stale, name) { // old.Stale: it never got to delete them
			out = append(out, name)
		}
	}
	return out
}

func (c *Controller) setModelProgress(m *ModelRec, done, total int64) {
	c.mu.Lock()
	m.BytesDone, m.BytesTotal = done, total
	c.mu.Unlock()
}

// downloadModel fetches each file of a controller-stored model, from Hugging Face (or the address set
// in Settings) or from the URLs of a "Download from URL" model, resuming .part files. gen is the run's
// number (startModelWorkLocked): a run that was paused, restarted or removed changes nothing.
func (c *Controller) downloadModel(ctx context.Context, m *ModelRec, gen int) {
	c.mu.Lock()
	dir, toShare := c.modelFileDir(m), m.Share != "" // the store, or a network folder marked for downloads (model_share.go)
	c.mu.Unlock()
	c.mu.Lock()
	urlSrc, urls, allowLocal, wantOne := m.Source == "url", append([]string{}, m.SourceURLs...), m.AllowLocal, m.WantSHA
	note := &c.hfNote
	if urlSrc || c.settings.ModelSource != "" { // a mirror's answers say nothing about the Hugging Face account
		note = nil
	}
	m.meter = newDLMeter(note)
	ctx = withMeter(ctx, m.meter)
	hfFiles, repos := append([]string{}, m.HFFiles...), make([]string, len(m.HFFiles))
	for i := range repos {
		repos[i] = m.repoOf(i)
	}
	c.mu.Unlock()
	fail := func(err error) {
		wait := ctx.Err() == nil && c.worthWaiting(err, urlSrc)
		c.mu.Lock()
		if !c.modelCurrent(m, gen) || m.Status == "paused" {
			c.mu.Unlock() // paused or replaced: the partial files stay, nothing is reported
			return
		}
		if m.WasDirect && !wait && ctx.Err() == nil {
			c.storeFailedLocked(m)
			c.mu.Unlock()
			log.Printf("model %s could not be stored on the controller, so nodes go on downloading it themselves: %v", m.Name, explainErr(err))
			if toShare && dir != "" {
				c.dropShareFolder(dir, m)
			} else {
				c.modelSavedNow(m.Name) // a crash in between must not leave a record that still says it is downloading
				c.dropStoredFiles(m)
			}
			go c.deliverNotification("model_failed", "Model not stored on the controller", fmt.Sprintf("%s could not be downloaded to the controller: %s Nodes can still use it and download it themselves. To try again, choose Store on controller on the Models page.", m.Name, sentence(explainErr(err))), "")
			return
		}
		m.Status, m.Error = "failed", explainErr(err)
		again := m.netTries > 0 // a retry of our own (net_retry.go): the failure was reported already
		if ctx.Err() != nil {
			m.Error = "cancelled"
		} else if wait {
			m.waitNet()
		}
		c.saveModelLocked(m)
		c.mu.Unlock()
		log.Printf("model %s download failed: %v", m.Name, explainErr(err))
		if ctx.Err() == nil && !(again && wait) {
			why := sentence(explainErr(err)) + " Retry on the Models page."
			if wait {
				why = waitNetText(explainErr(err))
			}
			go c.deliverNotification("model_failed", "Model download failed", fmt.Sprintf("%s could not be downloaded to the controller: %s", m.Name, why), "")
		}
	}
	if dir == "" {
		fail(errors.New("the network folder this model was being downloaded to is no longer set under Settings → Models"))
		return
	}
	if toShare {
		c.mu.Lock()
		share := m.Share
		c.mu.Unlock()
		if root := c.shareRoot(share); !shareRootMarked(root) {
			fail(errShareNotMounted(c.shareName(share), root)) // not mounted: this would be the controller's own disk
			return
		}
		// Outpost deletes only folders it made (the mark); a folder of that name that someone else made is left alone.
		if _, err := os.Stat(dir); err == nil {
			if _, err := os.Lstat(filepath.Join(dir, shareDownloadMark)); err != nil {
				fail(fmt.Errorf("a folder called %s is already in the network folder; add its model from Found on a disk on this page instead, or rename that folder", filepath.Base(dir)))
				return
			}
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		if toShare {
			err = fmt.Errorf("%v. %s", err, shareWriteHint(filepath.Dir(dir)))
		}
		fail(err)
		return
	}
	if toShare {
		if err := os.WriteFile(filepath.Join(dir, shareDownloadMark), []byte("Made by Outpost for a model download; Outpost deletes this folder when the model is removed.\n"), 0o644); err != nil {
			fail(fmt.Errorf("%v. %s", err, shareWriteHint(filepath.Dir(dir))))
			return
		}
	}
	base := c.modelBase()
	token := c.hfTokenFor(base)
	client := &http.Client{}
	srcURL := func(i int) string { return hfURLAt(base, repos[i], hfFiles[i]) }
	if urlSrc {
		token, client = "", urlClient(allowLocal)
		srcURL = func(i int) string { return urls[i] }
		if len(urls) > 0 {
			ctx = withSourceName(ctx, urlHost(urls[0]))
		}
	}
	// Sizes first, so progress covers all parts.
	sizes := make([]int64, len(hfFiles))
	var total int64
	for i, f := range hfFiles {
		if urlSrc {
			p, err := probeURL(ctx, client, urls[i])
			if err != nil {
				fail(err)
				return
			}
			sizes[i] = p.Bytes
			total += p.Bytes
			continue
		}
		hctx, cancel := context.WithTimeout(ctx, time.Minute) // a server that takes the connection and never answers
		req, _ := http.NewRequestWithContext(hctx, "HEAD", srcURL(i), nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		cancel()
		if err != nil {
			fail(fmt.Errorf("%s: %w", srcName(base), hideAddr(err)))
			return
		}
		resp.Body.Close()
		if !urlSrc && base == hfBase() {
			c.hfNote.see(resp)
			if resp.StatusCode == http.StatusPaymentRequired {
				fail(errors.New(hfLimitSpent))
				return
			}
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			fail(fmt.Errorf("%s refused %s (%s); the model may be gated: accept its license on huggingface.co and add a token in Settings", srcName(base), f, resp.Status))
			return
		}
		if resp.StatusCode != 200 {
			fail(fmt.Errorf("%s: %s for %s", srcName(base), httpSays(resp.StatusCode), f))
			return
		}
		if resp.ContentLength <= 0 {
			fail(fmt.Errorf("%s did not say how big %s is, so the disk space cannot be checked: use another address under Download models from", srcName(base), f))
			return
		}
		sizes[i] = resp.ContentLength
		total += resp.ContentLength
	}
	c.mu.Lock()
	stale := m.Stale
	c.mu.Unlock()
	for _, name := range stale {
		_ = os.Remove(filepath.Join(dir, name))
		dropPart(filepath.Join(dir, name+".part"))
	}
	if len(stale) > 0 {
		c.mu.Lock()
		m.Stale = nil
		if c.modelCurrent(m, gen) {
			c.saveModelLocked(m)
		}
		c.mu.Unlock()
		c.modelSavedNow(m.Name) // before anything new is written under those names
	}
	// Bytes already on disk from an earlier run do not need room again.
	var have int64
	for i, f := range hfFiles {
		local := filepath.Join(dir, path.Base(f))
		if st, err := os.Stat(local); err == nil {
			have += min(st.Size(), sizes[i])
		} else if st, err := os.Stat(local + ".part"); err == nil {
			have += min(st.Size(), sizes[i])
		}
	}
	others := int64(0)
	if !toShare && total > have {
		others = c.downloadsLeft(m)
	}
	if err := roomFor(dir, total-have+others); err != nil {
		if others > 0 {
			err = fmt.Errorf("%w. %s of that is for downloads that are still running", err, humanBytes(others))
		}
		fail(fmt.Errorf("the controller: %w", err))
		return
	}
	c.setModelProgress(m, 0, total)
	wants := make([]string, len(hfFiles)) // "" where the source publishes none (small files) or the lookup failed
	if urlSrc {
		if len(hfFiles) == 1 {
			wants[0] = wantOne
		}
	} else {
		wants = hfWantSumsOf(ctx, base, repos, token, hfFiles)
	}
	var files []ModelFile
	var before int64
	for i, f := range hfFiles {
		local := path.Base(f)
		dst := filepath.Join(dir, local)
		sum, err := downloadResumable(ctx, client, srcURL(i), token, dst, sizes[i], func(d int64) {
			c.setModelProgress(m, before+d, total)
		})
		if err != nil {
			fail(err)
			return
		}
		if wants[i] != "" && !strings.EqualFold(sum, wants[i]) {
			os.Remove(dst)
			fail(fmt.Errorf("%s does not match the checksum %s; the file was removed, click Retry", local, map[bool]string{true: "you gave", false: srcName(base) + " publishes for it"}[urlSrc]))
			return
		}
		before += sizes[i]
		files = append(files, ModelFile{Path: local, SHA256: sum, Bytes: sizes[i]})
	}
	c.mu.Lock()
	if !c.modelCurrent(m, gen) {
		c.mu.Unlock()
		return
	}
	m.filesChange(files)
	m.WasDirect = false
	m.Files, m.Status, m.Error, m.BytesDone, m.BytesTotal, m.readyAt, m.netTries = files, "ready", "", total, total, time.Now(), 0
	c.saveModelLocked(m)
	c.mu.Unlock()
	log.Printf("model %s downloaded (%s)", m.Name, humanBytes(total))
	c.fillModelShape(m)
}

// downloadsLeft is what the other downloads into the controller's own model store have still to write.
func (c *Controller) downloadsLeft(but *ModelRec) int64 {
	total := map[string]int64{} // by folder
	c.mu.Lock()
	for _, m := range c.models {
		if m != but && m.Status == "downloading" && m.Storage != "direct" && m.Share == "" {
			total[filepath.Join(c.modelsStoreDir(), m.Name)] = m.BytesTotal
		}
	}
	c.mu.Unlock()
	var n int64
	for dir, all := range total { // from the disk: a download that resumes counts from 0 again while it checks what it has
		n += max(0, all-dirBytes(dir))
	}
	return n
}

func hfURLAt(base, repo, file string) string {
	parts := strings.Split(file, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return base + "/" + repo + "/resolve/main/" + strings.Join(parts, "/") + "?download=true"
}

// downloadStallTimeout is how long a download may receive nothing before the
// connection is dropped and the download resumed. Without it a connection that
// goes silent (a router dropping the flow, a hung server) holds the download
// forever: the socket stays open and no read ever returns. A variable so tests
// can shorten it.
var downloadStallTimeout = 2 * time.Minute

// errDownloadStalled is the cause set when the stall timer cancels an attempt.
var errDownloadStalled = errors.New("no data received: the connection may be blocked or stalled, so try again")

// downloadResumable downloads url to dst (via dst.part) and returns its SHA-256.
// It retries with a Range request after a network error or a stall; the retry
// count starts again whenever an attempt received data, so a long download over
// a poor link is not given up after a handful of interruptions. A 4xx answer
// (gated, missing) is returned at once: asking again does not change it.
func downloadResumable(ctx context.Context, client *http.Client, u, token, dst string, size int64, progress func(int64)) (string, error) {
	if st, err := os.Stat(dst); err == nil && st.Size() == size {
		h := sha256.New()
		if _, err := hashKept(ctx, h, dst, progress); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	part := dst + ".part"
	trimPart(part)
	h := sha256.New()
	have, err := hashKept(ctx, h, part, progress)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if size > 0 && have > size { // a leftover from a different file: start again
		dropPart(part)
		h.Reset()
		have = 0
	}
	finish := func() (string, error) {
		if size > 0 && have != size {
			return "", fmt.Errorf("the download stopped early (%d of %d bytes): click Retry", have, size)
		}
		progress(have)
		if err := renameSynced(part, dst); err != nil {
			return "", err
		}
		dropPart(part) // its note
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	if size > 0 && have == size {
		// Everything arrived earlier but the rename did not happen (a crash).
		// Asking for the rest would get "416 Range Not Satisfiable".
		return finish()
	}
	client, closeIdle := ownConnections(client)
	defer closeIdle()
	arrived, odd := have > 0, 0
	for attempt := 0; ; attempt++ {
		before := have
		done, fatal, err := downloadAttempt(ctx, client, u, token, part, h, &have, size, &odd, progress)
		if fatal {
			return "", err
		}
		if done {
			return finish()
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if have > before {
			attempt, arrived = 0, true
		}
		if attempt >= 5 || (!arrived && attempt >= 2 && netguard.Unreachable(err)) {
			return "", err // nothing ever came: the server is not reachable, so say so soon
		}
		log.Printf("download %s: %v; retrying", path.Base(dst), explainErr(err))
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(2<<attempt) * time.Second):
		}
	}
}

// hashKept adds what an earlier run left at path to h. For a big model that takes minutes, so it tells progress how far it
// is and ends with ctx: a pause must not wait for it.
func hashKept(ctx context.Context, h hash.Hash, path string, progress func(int64)) (have int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var last time.Time
	for {
		if err := ctx.Err(); err != nil {
			return have, err
		}
		n, err := io.CopyN(h, f, 8<<20)
		have += n
		if err == io.EOF {
			return have, nil
		}
		if err != nil {
			return have, err
		}
		if time.Since(last) > time.Second {
			progress(have)
			last = time.Now()
		}
	}
}

// partSavedEvery is how much of a download a power cut can cost.
var partSavedEvery = 20 * time.Second

// downloadAttempt makes one request and appends what arrives to part, keeping
// h and *have in step with the file. done means the body was read to its end;
// fatal means the error must not be retried. limit, when above zero, is the size the
// file was announced with: a server that sends more is cut off there, so it cannot fill the disk.
// A big file is fetched in pieces (download_ranges.go) until the server has answered oddly for them in two
// attempts in a row, which *odd counts: then it is asked for the rest in one go.
func downloadAttempt(ctx context.Context, client *http.Client, u, token, part string, h hash.Hash, have *int64, limit int64, odd *int, progress func(int64)) (done, fatal bool, err error) {
	actx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(downloadStallTimeout, func() { cancel(errDownloadStalled) })
	defer stall.Stop()
	// A cancelled request reports "context canceled"; say why instead.
	why := func(err error) error {
		if ctx.Err() == nil && context.Cause(actx) == errDownloadStalled {
			return fmt.Errorf("%w for %s, connection dropped", errDownloadStalled, downloadStallTimeout)
		}
		return err
	}

	req, _ := http.NewRequestWithContext(actx, "GET", u, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	version := "" // of the file the part comes from, as the server named it when the part was begun
	if *have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", *have))
		if version = partVersion(part); version != "" {
			req.Header.Set("If-Range", version) // a server with another file by now sends all of it
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, false, why(hideAddr(err)) // an address may carry a key, and this text is shown to everyone
	}
	meterResponse(ctx, resp)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		code := resp.StatusCode
		fatal = code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
		return false, fatal, fmt.Errorf("%s: %s", sourceName(ctx), resp.Status)
	}
	if resp.StatusCode == http.StatusPartialContent && *have > 0 && otherVersion(resp.Header, version) {
		// A server that does not know If-Range sent the rest of the new file: joined to the old start it is neither.
		dropPart(part)
		h.Reset()
		*have = 0
		return false, false, fmt.Errorf("%s: the file changed while it was being downloaded, so the download starts again", sourceName(ctx))
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if resp.StatusCode == http.StatusOK || *have == 0 {
		// The server sent the whole file (it ignored the Range): start over.
		h.Reset()
		*have = 0
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	if *have == 0 {
		version = sourceVersion(resp.Header)
		markPartOf(part, 0, version)
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return false, true, err
	}
	defer f.Close()
	saver := &partSaver{f: f, part: part, version: version, last: time.Now()}
	defer saver.wait()
	last := time.Now()
	room := watchRoom(part)
	put := func(b []byte) error {
		if err := room.check(); err != nil {
			return err
		}
		if err := writeAndHash(f, h, b); err != nil {
			return err
		}
		*have += int64(len(b))
		if time.Since(last) > time.Second {
			progress(*have)
			last = time.Now()
		}
		saver.wrote(*have)
		return nil
	}
	end := func() (bool, bool, error) {
		// Close reports a failed flush (a full disk on some filesystems).
		if cerr := f.Close(); cerr != nil {
			return false, true, cerr
		}
		return true, false, nil
	}
	if *odd < 2 && canRange(resp, *have, limit, version) {
		var werr error
		wasOdd, err := fetchRanges(ctx, client, resp, limit, version, have,
			func() { stall.Reset(downloadStallTimeout) }, why, func() { cancel(nil) },
			func(b []byte) error { werr = put(b); return werr })
		if wasOdd {
			*odd++
		} else {
			*odd = 0
		}
		if werr != nil {
			return false, true, werr
		}
		saver.wait()
		saver.save(*have) // what is on disk for sure is where a later run goes on
		if err != nil {
			return false, false, err
		}
		return end()
	}
	buf := make([]byte, 1<<20)
	for {
		k, rerr := resp.Body.Read(buf)
		if k > 0 {
			stall.Reset(downloadStallTimeout)
			if limit > 0 && *have+int64(k) > limit {
				return false, true, fmt.Errorf("%s sent more than the %s it announced for this file; stopped", sourceName(ctx), humanBytes(limit))
			}
			if err := put(buf[:k]); err != nil {
				return false, true, err
			}
		}
		if rerr != nil {
			saver.wait()
			saver.save(*have)
		}
		if rerr == io.EOF {
			return end()
		}
		if rerr != nil {
			return false, false, why(rerr)
		}
	}
}

// sourceVersion is what tells this answer's file from another one under the same address: its ETag (a weak one cannot
// go in If-Range), else its date.
func sourceVersion(h http.Header) string {
	if tag := h.Get("ETag"); strings.HasPrefix(tag, `"`) {
		return tag
	}
	return h.Get("Last-Modified")
}

// otherVersion reports that the answer names a version other than version (a sourceVersion). An answer that names none of
// that kind says nothing.
func otherVersion(h http.Header, version string) bool {
	name := "Last-Modified"
	if strings.HasPrefix(version, `"`) {
		name = "ETag"
	}
	got := h.Get(name)
	return version != "" && got != "" && got != version
}

// modelTrashMark is in the name of a removed model's folder while its files are being deleted. It is not a
// valid model name, so such a folder is never listed, loaded or found as a model.
const modelTrashMark = "~removed~"

func (c *Controller) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir := filepath.Join(c.modelsStoreDir(), name)
	var trash string
	var run chan struct{}
	c.mu.Lock()
	m, ok := c.models[name]
	if ok {
		delete(c.models, name)
		c.skipShareModelLocked(m)
		if m.cancel != nil {
			m.cancel()
		}
		run = m.running
		// Move the folder aside before the lock is released. Deleting it later by its own name could
		// delete the files of a model added again under that name in the meantime.
		c.files.drop(c.modelRecordPath(name)) // a record being written now goes with the folder, or fails without it
		forgetUnsaved(dir)
		trash = dir + modelTrashMark + randHex(4)
		if err := os.Rename(dir, trash); err != nil {
			trash = "" // no folder, or (Windows) a download still has a file in it open
		}
	}
	c.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	}
	if trash == "" {
		// Windows moves no folder in which a file is open, and that can be the record being written: once more after it.
		c.modelSavedNow(name)
		c.mu.Lock()
		if c.models[name] == nil {
			if t := dir + modelTrashMark + randHex(4); os.Rename(dir, t) == nil {
				trash = t
			}
		}
		c.mu.Unlock()
	}
	syncDir(c.modelsStoreDir())   // or a power cut brings the model back
	c.removeShareDownload(m, run) // a model Outpost downloaded into a network folder; found ones are left there
	go func() {
		if trash != "" {
			os.RemoveAll(trash)
			return
		}
		// The folder could not be moved: wait for the cancelled download to close its file, then delete
		// it under its own name unless the name is in the library again.
		select {
		case <-runDone(run):
		case <-time.After(30 * time.Second):
		}
		time.Sleep(200 * time.Millisecond)
		c.mu.Lock()
		again := c.models[name] != nil
		c.mu.Unlock()
		if !again {
			os.RemoveAll(dir)
		}
	}()
	c.settingsSavedNow() // that a network folder must not add it again (skipShareModelLocked)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// runDone is closed when a model's latest download run has exited (at once when there was none).
func runDone(run chan struct{}) <-chan struct{} {
	if run != nil {
		return run
	}
	done := make(chan struct{})
	close(done)
	return done
}

func (c *Controller) handleRetryModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	c.mu.Lock()
	m, ok := c.models[name]
	if !ok || m.Status != "failed" {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "only failed downloads can be retried"})
		return
	}
	if m.Source == "share" {
		m.Hashing, m.Error = true, ""
		c.mu.Unlock()
		go c.checkShareModel(m)
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if m.Source == "upload" || m.Source == "disk" || m.Source == "node" {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this model cannot be retried here: remove it and add it again (for an upload, choose the files again under Add a model, Upload)"})
		return
	}
	m.netTries = 0 // asked for by hand
	c.startModelWorkLocked(m)
	c.mu.Unlock()
	c.modelSavedNow(name)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleServeModelFile streams a model file to an authenticated node (supports Range).
func (c *Controller) handleServeModelFile(w http.ResponseWriter, r *http.Request) {
	if c.nodeFromBearer(r) == nil {
		writeJSON(w, 401, ErrInfo{Code: "bad_key", Message: "unknown node key"})
		return
	}
	name := r.PathValue("name")
	idx, err := strconv.Atoi(r.PathValue("index"))
	c.mu.Lock()
	m, ok := c.models[name]
	var f ModelFile
	var dir, share string
	offline := false
	if ok && m.Status == "ready" && err == nil && idx >= 0 && idx < len(m.Files) {
		f, dir, offline, share = m.Files[idx], c.modelFileDir(m), m.Offline, m.Share
	} else {
		ok = false
	}
	if ok && dir != "" {
		c.serveStartLocked(name) // counted under the same lock as the look-up, so an unstore cannot slip in between
		defer c.serveEnd(name)
	}
	c.mu.Unlock()
	if !ok || dir == "" {
		writeJSON(w, 404, ErrInfo{Code: "no_model", Message: "model not available"})
		return
	}
	if offline {
		writeJSON(w, 503, ErrInfo{Code: "share_offline", Message: "the network folder that holds this model is not responding"})
		return
	}
	if !modelFileInside(f.Path) {
		writeJSON(w, 404, ErrInfo{Code: "no_model", Message: "model not available"})
		return
	}
	if share != "" && !shareFileInside(c.shareRoot(share), filepath.Join(dir, f.Path)) {
		writeJSON(w, 404, ErrInfo{Code: "no_model", Message: "model file leads outside its network folder"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, filepath.Join(dir, filepath.FromSlash(f.Path)))
}

// handleHFFiles lists .gguf files in a Hugging Face repo, grouping split parts.
func (c *Controller) handleHFFiles(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	repo = strings.TrimPrefix(strings.TrimPrefix(repo, "https://huggingface.co/"), "huggingface.co/")
	base := c.modelBase()
	repo = strings.Trim(repo, "/")
	if !hfRepoRe.MatchString(repo) {
		writeJSON(w, 400, map[string]string{"error": "enter a repo like owner/name"})
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "GET", base+"/api/models/"+repo+"/tree/main?recursive=true", nil)
	if t := c.hfTokenFor(base); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": srcName(base) + ": " + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		writeJSON(w, 502, map[string]string{"error": srcName(base) + ": " + httpSays(resp.StatusCode)})
		return
	}
	var tree []struct {
		Type string `json:"type"`
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tree); err != nil {
		writeJSON(w, 502, map[string]string{"error": srcName(base) + " gave an answer Outpost cannot read: try again later"})
		return
	}
	type group struct {
		Name  string    `json:"name"`
		Files []string  `json:"files"`
		Bytes int64     `json:"bytes"`
		Fits  []NodeFit `json:"fits"`
	}
	groups := map[string]*group{}
	mmprojs := []string{} // vision projectors, offered separately
	for _, t := range tree {
		if t.Type == "file" && strings.HasSuffix(t.Path, ".gguf") && isMMProj(t.Path) {
			mmprojs = append(mmprojs, t.Path)
			continue
		}
		if t.Type != "file" || !strings.HasSuffix(t.Path, ".gguf") {
			continue
		}
		key := splitPartRe.ReplaceAllString(strings.TrimSuffix(t.Path, ".gguf"), "")
		g := groups[key]
		if g == nil {
			g = &group{Name: path.Base(key)}
			groups[key] = g
		}
		g.Files = append(g.Files, t.Path)
		g.Bytes += t.Size
	}
	out := []*group{}
	ctx := 8192
	if v, err := strconv.Atoi(r.URL.Query().Get("ctx")); err == nil && v > 0 {
		ctx = v
	}
	for _, g := range groups {
		sort.Strings(g.Files)
		c.mu.Lock()
		g.Fits = c.rateFitsLocked(c.nodeFitsLocked(needOf("", g.Bytes, ctx, nil)), "", g.Bytes, ctx, nil) // the headers of a listing are not read
		c.mu.Unlock()
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bytes < out[j].Bytes })
	sort.Strings(mmprojs)
	res := map[string]any{"repo": repo, "groups": out, "mmproj": mmprojs}
	if len(out) == 0 { // no GGUF: is it a folder model that vLLM could serve?
		entries := make([]hfTreeEntry, 0, len(tree))
		var size int64
		for _, t := range tree {
			entries = append(entries, hfTreeEntry{Type: t.Type, Path: t.Path, Size: t.Size})
		}
		if files, err := hfFolderFiles(entries, repo); err == nil {
			pick := map[string]bool{}
			for _, f := range files {
				pick[f] = true
			}
			for _, t := range tree {
				if pick[t.Path] {
					size += t.Size
				}
			}
			c.mu.Lock()
			res["folder"] = map[string]any{"files": len(files), "bytes": size, "fits": c.rateFitsLocked(c.vllmFitsLocked([]ModelFile{{Path: "model.safetensors", Bytes: size}}), "", size, 0, nil)}
			c.mu.Unlock()
		}
	}
	writeJSON(w, 200, res)
}

func modelFilesPresent(dir string, files []ModelFile) bool {
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(dir, f.Path)); err != nil {
			return false
		}
	}
	return true
}

// hfWantSumsOf is hfWantSums for files that each have a repository.
func hfWantSumsOf(ctx context.Context, base string, repos []string, token string, files []string) []string {
	out, of := make([]string, len(files)), map[string][]int{}
	for i, r := range repos {
		of[r] = append(of[r], i)
	}
	for r, at := range of {
		names := make([]string, len(at))
		for k, i := range at {
			names[k] = files[i]
		}
		for k, sum := range hfWantSums(ctx, base, r, token, names) {
			out[at[k]] = sum
		}
	}
	return out
}

// hfWantSums returns the SHA-256 Hugging Face publishes for each of files (large LFS files carry it in the tree
// listing), "" for a file without one. When the listing cannot be read it returns all "": a download is then
// checked only for its size, as before, instead of failing because the API is down.
func hfWantSums(ctx context.Context, base, repo, token string, files []string) []string {
	out := make([]string, len(files))
	tree, err := hfTree(ctx, base, repo, token)
	if err != nil {
		log.Printf("the checksums of %s could not be looked up, so its files were not compared with them: %v", repo, explainErr(err))
		return out
	}
	by := map[string]string{}
	for _, e := range tree {
		if e.LFS != nil {
			by[e.Path] = e.LFS.OID
		}
	}
	for i, f := range files {
		out[i] = by[f]
	}
	return out
}
