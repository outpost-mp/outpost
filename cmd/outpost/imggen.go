package main

// Image generation (design/image-video-generation.md, phase 1). Nodes run
// stable-diffusion.cpp's sd-server the way they run llama-server; the
// controller owns the catalog, the memory estimate and the stored results.
// This file is shared: the catalog, the memory estimate, the job spec and the
// sd-server command line are pure and tested without a GPU.

import (
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kinds of generation.
const (
	genImage = "image"
	genVideo = "video"
)

// ImageFileDef is one file of an image model: which sd-server argument takes it
// and where to download it.
type ImageFileDef struct {
	Flag  string `json:"flag"`  // sd-server argument, e.g. --diffusion-model, --vae, --llm, or -m for a single-file checkpoint
	Repo  string `json:"repo"`  // Hugging Face repository
	Match string `json:"match"` // file in the repo: an exact base name, or part of the path that matches exactly one file (case-insensitive)
	Bytes int64  `json:"bytes"` // approximate size for the fit estimate; the real size and checksum come from Hugging Face at download time
	Aux   bool   `json:"aux"`   // text encoder or VAE: can wait in system RAM while the diffusion model runs
}

// ImageModelDef is one entry of the built-in image catalog.
type ImageModelDef struct {
	ID         string         `json:"id"`
	Label      string         `json:"label"`
	Kind       string         `json:"kind"` // image | video
	About      string         `json:"about"`
	License    string         `json:"license"`
	LicenseURL string         `json:"license_url"`
	Restricted bool           `json:"restricted"` // the license limits use (non-commercial, research): needs an accept click
	Files      []ImageFileDef `json:"files"`
	// Defaults the Create form starts from.
	Size      int     `json:"size"`             // default width and height (video: the width)
	Height    int     `json:"height,omitempty"` // video: default height (Size is the width)
	Frames    int     `json:"frames,omitempty"` // video: default frame count
	FPS       int     `json:"fps,omitempty"`    // video: default frames per second
	Steps     int     `json:"steps"`
	CFG       float64 `json:"cfg"`
	Sampler   string  `json:"sampler"`
	Negative  bool    `json:"negative"`   // the model uses a negative prompt
	ComputeMB int     `json:"compute_mb"` // compute buffer per megapixel, an estimate until a real run on the node reports it
	// What the newer models need besides (GenTune), and the oldest stable-diffusion.cpp that knows the model: the number in
	// its release name (master-1218-...). A model with a MinBuild also needs a node that knows GenTune (featGenTune).
	Tune     GenTune `json:"-"`
	MinBuild int     `json:"min_build,omitempty"`
	Input    string  `json:"input,omitempty"`   // the model can (optional) or has to (required) start from a picture: gen_input.go
	Untried  bool    `json:"untried,omitempty"` // nobody has run it with stable-diffusion.cpp for Outpost yet; the page says so
}

// GenTune is what a model asks of sd-server beyond size, steps and guidance. Zero values are left to sd-server.
type GenTune struct {
	FlowShift float64   `json:"flow_shift,omitempty"`
	Scheduler string    `json:"scheduler,omitempty"`
	Sigmas    []float64 `json:"sigmas,omitempty"`     // a fixed schedule of a distilled model: only for its own number of steps
	Guidance  float64   `json:"guidance,omitempty"`   // distilled guidance (the FLUX dev models)
	VAETiling bool      `json:"vae_tiling,omitempty"` // turn latents into pixels in tiles: slower, far less memory
}

// featGenTune is what a node says when it knows GenTune and the model file arguments in genFlags that came with it.
const featGenTune = "node.gen.tune"

// tuneFor is a model's GenTune for a picture with that many steps: a fixed schedule only fits its own number.
func (d *ImageModelDef) tuneFor(steps int) GenTune {
	t := d.Tune
	if steps != d.Steps {
		t.Sigmas = nil
	}
	return t
}

// sdBuildNumber is the number in a stable-diffusion.cpp release name (master-1352-400a530), or 0 when it has none.
func sdBuildNumber(build string) int {
	p := strings.Split(build, "-")
	if len(p) < 3 || p[0] != "master" {
		return 0
	}
	n, err := strconv.Atoi(p[1])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// sdTooOld says whether a build is known to be older than a model needs. A name without a number is not held against it.
func sdTooOld(build string, d *ImageModelDef) bool {
	n := sdBuildNumber(build)
	return n > 0 && n < d.MinBuild
}

// DefaultHeight is the height the form starts from.
func (d *ImageModelDef) DefaultHeight() int {
	if d.Height > 0 {
		return d.Height
	}
	return d.Size
}

// Dir is the model folder name on a node (nodes store image models next to LLMs).
func (d *ImageModelDef) Dir() string { return "img-" + d.ID }

// Bytes is the total download size (approximate).
func (d *ImageModelDef) Bytes() (total, aux int64) {
	for _, f := range d.Files {
		total += f.Bytes
		if f.Aux {
			aux += f.Bytes
		}
	}
	return
}

// imageCatalog is the curated list for v1. File names inside the repositories are
// matched, not hard-coded, and resolved against Hugging Face when a model is
// downloaded; sizes and compute figures are estimates (nothing here has run on a GPU).
var imageCatalog = []ImageModelDef{
	{
		ID: "flux1-schnell-q8", Label: "FLUX.1 schnell (Q8)", Kind: genImage,
		About:   "Fast, high quality images in 4 steps. Needs about 24 GB in total; on a 16 GB card the text encoders wait in system RAM.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/black-forest-labs/FLUX.1-schnell",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/FLUX.1-schnell-gguf", Match: "q8_0.gguf", Bytes: 12_700 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/z_image_turbo", Match: "ae.safetensors", Bytes: 335 << 20, Aux: true}, // the same FLUX autoencoder, from a repository that needs no license click
			{Flag: "--clip_l", Repo: "comfyanonymous/flux_text_encoders", Match: "clip_l.safetensors", Bytes: 246 << 20, Aux: true},
			{Flag: "--t5xxl", Repo: "comfyanonymous/flux_text_encoders", Match: "t5xxl_fp16.safetensors", Bytes: 9_800 << 20, Aux: true},
		},
		Size: 1024, Steps: 4, CFG: 1, Sampler: "euler", ComputeMB: 1300,
	},
	{
		ID: "sdxl-turbo", Label: "SDXL-Turbo", Kind: genImage,
		About:   "One file, 1 to 4 steps: very quick drafts at 512 to 1024 pixels. Works on small GPUs and, slowly, on CPUs.",
		License: "Stability AI non-commercial research license", LicenseURL: "https://huggingface.co/stabilityai/sdxl-turbo", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "-m", Repo: "stabilityai/sdxl-turbo", Match: "sd_xl_turbo_1.0_fp16.safetensors", Bytes: 6_900 << 20},
		},
		Size: 512, Steps: 4, CFG: 1, Sampler: "euler_a", Negative: true, ComputeMB: 1800,
	},
	{
		ID: "z-image-turbo-q4", Label: "Z-Image Turbo (Q4)", Kind: genImage,
		About:   "Modern 6B model in 8 steps with a Qwen text encoder; good at text in pictures. Fits a 12 GB card.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/Tongyi-MAI/Z-Image-Turbo",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/Z-Image-Turbo-GGUF", Match: "z_image_turbo-Q4_K.gguf", Bytes: 3_900 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/z_image_turbo", Match: "ae.safetensors", Bytes: 335 << 20, Aux: true},
			{Flag: "--llm", Repo: "unsloth/Qwen3-4B-Instruct-2507-GGUF", Match: "Qwen3-4B-Instruct-2507-Q4_K_M.gguf", Bytes: 2_500 << 20, Aux: true},
		},
		Size: 1024, Steps: 8, CFG: 1, Sampler: "euler", ComputeMB: 1200,
	},
	{
		ID: "wan21-t2v-1.3b", Label: "Wan 2.1 text-to-video 1.3B", Kind: genVideo,
		About:   "Short clips (about 2 seconds at 832 by 480) from a prompt. The smallest Wan model: slow, but it fits a 12 GB card and, very slowly, a CPU. Expect minutes per clip.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/Wan-AI/Wan2.1-T2V-1.3B",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "Comfy-Org/Wan_2.1_ComfyUI_repackaged", Match: "wan2.1_t2v_1.3B_fp16.safetensors", Bytes: 2_900 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/Wan_2.1_ComfyUI_repackaged", Match: "wan_2.1_vae.safetensors", Bytes: 254 << 20, Aux: true},
			{Flag: "--t5xxl", Repo: "city96/umt5-xxl-encoder-gguf", Match: "umt5-xxl-encoder-Q8_0.gguf", Bytes: 6_200 << 20, Aux: true},
		},
		Size: 832, Height: 480, Frames: 33, FPS: 16, Steps: 20, CFG: 6, Sampler: "euler", Negative: true, ComputeMB: 150,
	},
	// ---- Models added in December 2026. File names, sizes and settings were read from Hugging Face and from
	// stable-diffusion.cpp's own recipes (examples/server/recipes) on 2026-12-30. Untried: see ImageModelDef.
	{
		ID: "sd15-q8", Label: "Stable Diffusion 1.5 (Q8)", Kind: genImage, MinBuild: 563,
		About:   "The classic small model: under 2 GB, made for 512 by 512. Runs on almost anything, a processor included. Older quality.",
		License: "CreativeML OpenRAIL-M", LicenseURL: "https://huggingface.co/spaces/CompVis/stable-diffusion-license",
		Files: []ImageFileDef{{Flag: "-m", Repo: "gpustack/stable-diffusion-v1-5-GGUF", Match: "stable-diffusion-v1-5-Q8_0.gguf", Bytes: 1_794 << 20}},
		Size:  512, Steps: 20, CFG: 7, Sampler: "euler_a", Negative: true, ComputeMB: 2400,
	},
	{
		ID: "sdxl-base-q8", Label: "Stable Diffusion XL base (Q8)", Kind: genImage, MinBuild: 563,
		About:   "The full SDXL, slower and better than Turbo, at 1024 by 1024. Fits an 8 GB card.",
		License: "CreativeML OpenRAIL++-M", LicenseURL: "https://huggingface.co/stabilityai/stable-diffusion-xl-base-1.0/blob/main/LICENSE.md",
		Files: []ImageFileDef{{Flag: "-m", Repo: "gpustack/stable-diffusion-xl-base-1.0-GGUF", Match: "stable-diffusion-xl-base-1.0-Q8_0.gguf", Bytes: 4_807 << 20}},
		Size:  1024, Steps: 25, CFG: 7, Sampler: "euler_a", Negative: true, ComputeMB: 1800,
	},
	{
		ID: "sd35-medium-q8", Label: "Stable Diffusion 3.5 Medium (Q8)", Kind: genImage, Untried: true, MinBuild: 563,
		About:   "A 2.5B model with its three text encoders in one file. Fits a 12 GB card.",
		License: "Stability AI Community license", LicenseURL: "https://huggingface.co/stabilityai/stable-diffusion-3.5-medium/blob/main/LICENSE.md", Restricted: true,
		Files: []ImageFileDef{{Flag: "-m", Repo: "gpustack/stable-diffusion-v3-5-medium-GGUF", Match: "stable-diffusion-v3-5-medium-Q8_0.gguf", Bytes: 9_561 << 20}},
		Size:  1024, Steps: 20, CFG: 4.5, Sampler: "euler", Negative: true, ComputeMB: 1500,
	},
	{
		ID: "sd35-large-turbo-q4", Label: "Stable Diffusion 3.5 Large Turbo (Q4)", Kind: genImage, Untried: true, MinBuild: 563,
		About:   "The 8B Stable Diffusion 3.5 in 4 steps, text encoders included in the file. Fits a 16 GB card.",
		License: "Stability AI Community license", LicenseURL: "https://huggingface.co/stabilityai/stable-diffusion-3.5-large-turbo/blob/main/LICENSE.md", Restricted: true,
		Files: []ImageFileDef{{Flag: "-m", Repo: "gpustack/stable-diffusion-v3-5-large-turbo-GGUF", Match: "stable-diffusion-v3-5-large-turbo-Q4_0.gguf", Bytes: 11_389 << 20}},
		Size:  1024, Steps: 4, CFG: 1, Sampler: "euler", ComputeMB: 1500,
	},
	{
		ID: "flux2-klein-4b-q8", Label: "FLUX.2 klein 4B (Q8)", Kind: genImage, Input: inputOptional, MinBuild: 563,
		About:   "Fast and good: 4 steps, open license. Fits an 8 GB card with the text encoder in system RAM.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/black-forest-labs/FLUX.2-klein-4B",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/FLUX.2-klein-4B-GGUF", Match: "flux-2-klein-4b-Q8_0.gguf", Bytes: 4_101 << 20},
			flux2VAE,
			{Flag: "--llm", Repo: "unsloth/Qwen3-4B-GGUF", Match: "Qwen3-4B-Q4_K_M.gguf", Bytes: 2_381 << 20, Aux: true},
		},
		Size: 1024, Steps: 4, CFG: 1, Sampler: "euler", ComputeMB: 1300,
	},
	{
		ID: "flux2-klein-9b-q4", Label: "FLUX.2 klein 9B (Q4)", Kind: genImage, Input: inputOptional, Untried: true, MinBuild: 563,
		About:   "The bigger klein: more detail, still 4 steps. Fits an 8 to 12 GB card.",
		License: "FLUX non-commercial license", LicenseURL: "https://huggingface.co/black-forest-labs/FLUX.2-klein-9B", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/FLUX.2-klein-9B-GGUF", Match: "flux-2-klein-9b-Q4_0.gguf", Bytes: 5_356 << 20},
			flux2VAE,
			{Flag: "--llm", Repo: "unsloth/Qwen3-8B-GGUF", Match: "Qwen3-8B-Q4_K_M.gguf", Bytes: 4_794 << 20, Aux: true},
		},
		Size: 1024, Steps: 4, CFG: 1, Sampler: "euler", ComputeMB: 1300,
	},
	{
		ID: "flux2-dev-q4", Label: "FLUX.2 dev (Q4)", Kind: genImage, Input: inputOptional, Untried: true, MinBuild: 563,
		About:   "The large FLUX.2: top quality, slow. Needs a 24 GB card and about 16 GB of system RAM for the text encoder.",
		License: "FLUX non-commercial license", LicenseURL: "https://huggingface.co/black-forest-labs/FLUX.2-dev", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "city96/FLUX.2-dev-gguf", Match: "flux2-dev-Q4_K_M.gguf", Bytes: 19_152 << 20},
			flux2VAE,
			{Flag: "--llm", Repo: "unsloth/Mistral-Small-3.2-24B-Instruct-2506-GGUF", Match: "Mistral-Small-3.2-24B-Instruct-2506-Q4_K_M.gguf", Bytes: 13_669 << 20, Aux: true},
		},
		Size: 1024, Steps: 20, CFG: 1, Sampler: "euler", ComputeMB: 1500, Tune: GenTune{Guidance: 4},
	},
	{
		ID: "flux3-klein-q8", Label: "FLUX.3 Image klein (Q8)", Kind: genImage, Input: inputOptional, MinBuild: 968,
		About:   "The newest small FLUX, 16 steps. Fits an 8 to 12 GB card.",
		License: "FLUX Kommunity License", LicenseURL: "https://huggingface.co/black-forest-labs/flux-3-image-klein/blob/main/LICENSE.md", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/flux-3-image-klein-GGUF", Match: "flux3-image-klein-Q8_0.gguf", Bytes: 5_867 << 20},
			flux2VAE,
			{Flag: "--llm", Repo: "Qwen/Qwen3-VL-4B-Instruct-GGUF", Match: "Qwen3VL-4B-Instruct-Q4_K_M.gguf", Bytes: 2_382 << 20, Aux: true},
		},
		Size: 1024, Steps: 16, CFG: 1, Sampler: "euler", ComputeMB: 1300,
	},
	{
		ID: "qwen-image-21-turbo-q4", Label: "Qwen Image 2.1 Turbo (Q4)", Kind: genImage, Input: inputOptional, MinBuild: 959,
		About:   "8 steps, strong at text in pictures. Can draw on a transparent background when the prompt asks for it. Fits an 8 GB card.",
		License: "Qwen Research license", LicenseURL: "https://huggingface.co/Qwen/Qwen-Image-2.1-Turbo/blob/main/LICENSE", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "unsloth/Qwen-Image-2.1-Turbo-GGUF", Match: "qwen-image-2.1-turbo-Q4_K_M.gguf", Bytes: 4_005 << 20},
			qwen21VAE, qwen3VL8B,
		},
		Size: 1024, Steps: 8, CFG: 1, Sampler: "euler", ComputeMB: 1300,
		Tune: GenTune{Sigmas: []float64{1, 0.978453, 0.95418, 0.926626, 0.89508, 0.845148, 0.704534, 0.414568, 0}},
	},
	{
		ID: "qwen-image-21-q4", Label: "Qwen Image 2.1 (Q4)", Kind: genImage, Input: inputOptional, MinBuild: 883,
		About:   "The full Qwen Image 2.1: 20 steps, follows long prompts, strong at text in pictures. Fits an 8 GB card.",
		License: "Qwen Research license", LicenseURL: "https://huggingface.co/Qwen/Qwen-Image-2.1/blob/main/LICENSE", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/Qwen-Image-2.1-GGUF", Match: "qwen_image_2.1-Q4_K.gguf", Bytes: 4_003 << 20},
			qwen21VAE, qwen3VL8B,
		},
		Size: 1024, Steps: 20, CFG: 6, Sampler: "euler", Negative: true, ComputeMB: 1300,
	},
	{
		ID: "ideogram-46-dev-q4", Label: "Ideogram 4.6 dev (Q4)", Kind: genImage, MinBuild: 1218,
		About:   "Posters, logos and lettering in 12 steps. Fits an 8 to 12 GB card.",
		License: "Ideogram 4.6 non-commercial license", LicenseURL: "https://huggingface.co/ideogram-ai/Ideogram-4.6-dev/blob/main/model_licenses/LICENSE-IDEOGRAM-4-6-NON-COMMERCIAL", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/Ideogram-4.6-dev-GGUF", Match: "ideogram_4.6-Q4_K_M.gguf", Bytes: 5_540 << 20},
			flux2VAE, qwen3VL8B,
		},
		Size: 1024, Steps: 12, CFG: 1, Sampler: "euler", ComputeMB: 1300, Tune: GenTune{Scheduler: "logit_normal"},
	},
	{
		ID: "ernie-image-turbo-q4", Label: "ERNIE Image Turbo (Q4)", Kind: genImage, Untried: true, MinBuild: 570,
		About:   "Baidu's 8B model in 8 steps, open license. Fits an 8 GB card.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/baidu/ERNIE-Image-Turbo",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "unsloth/ERNIE-Image-Turbo-GGUF", Match: "ernie-image-turbo-Q4_K_M.gguf", Bytes: 4_787 << 20},
			flux2VAE,
			{Flag: "--llm", Repo: "unsloth/Ministral-3-3B-Instruct-2512-GGUF", Match: "Ministral-3-3B-Instruct-2512-Q4_K_M.gguf", Bytes: 2_047 << 20, Aux: true},
		},
		Size: 1024, Steps: 8, CFG: 1, Sampler: "euler", ComputeMB: 1300,
	},
	{
		ID: "moss-image-sft-q4", Label: "MOSS Image SFT (Q4)", Kind: genImage, Untried: true, MinBuild: 973,
		About:   "A 5B model with a Qwen3.5 text encoder, open license. Fits a 6 to 8 GB card.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/OpenMOSS-Team/MOSS-Image-SFT",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/MOSS-Image-SFT-GGUF", Match: "MOSS-Image-SFT-Q4_K.gguf", Bytes: 3_173 << 20},
			flux2VAE,
			{Flag: "--llm", Repo: "unsloth/Qwen3.5-9B-GGUF", Match: "Qwen3.5-9B-Q4_K_M.gguf", Bytes: 5_417 << 20, Aux: true},
			{Flag: "--tokenizer", Repo: "OpenMOSS-Team/MOSS-Image-Base", Match: "tokenizer/tokenizer.json", Bytes: 19 << 20, Aux: true},
		},
		Size: 1024, Steps: 20, CFG: 3, Sampler: "euler", Negative: true, ComputeMB: 1300, Tune: GenTune{FlowShift: 5},
	},
	{
		ID: "ovis-image-7b-q4", Label: "Ovis Image 7B (Q4)", Kind: genImage, Untried: true, MinBuild: 563,
		About:   "Made for text in pictures, open license. 20 steps. Fits an 8 GB card.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/ATH-MaaS/Ovis-Image-7B",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/Ovis-Image-7B-GGUF", Match: "ovis_image-Q4_0.gguf", Bytes: 4_006 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/z_image_turbo", Match: "ae.safetensors", Bytes: 319 << 20, Aux: true},
			{Flag: "--llm", Repo: "Comfy-Org/Ovis-Image", Match: "ovis_2.5.safetensors", Bytes: 4_903 << 20, Aux: true},
		},
		Size: 1024, Steps: 20, CFG: 5, Sampler: "euler", Negative: true, ComputeMB: 1300,
	},
	{
		ID: "flux1-kontext-q4", Label: "FLUX.1 Kontext dev (Q4)", Kind: genImage, Input: inputRequired, Untried: true, MinBuild: 563,
		About:   "Changes a picture you add: say what should be different, and the rest stays as it is. 20 steps. Fits a 12 GB card.",
		License: "FLUX non-commercial license", LicenseURL: "https://huggingface.co/black-forest-labs/FLUX.1-Kontext-dev/blob/main/LICENSE.md", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "QuantStack/FLUX.1-Kontext-dev-GGUF", Match: "flux1-kontext-dev-Q4_K_M.gguf", Bytes: 6_610 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/z_image_turbo", Match: "ae.safetensors", Bytes: 319 << 20, Aux: true},
			{Flag: "--clip_l", Repo: "comfyanonymous/flux_text_encoders", Match: "clip_l.safetensors", Bytes: 234 << 20, Aux: true},
			{Flag: "--t5xxl", Repo: "comfyanonymous/flux_text_encoders", Match: "t5xxl_fp8_e4m3fn.safetensors", Bytes: 4_667 << 20, Aux: true},
		},
		Size: 1024, Steps: 20, CFG: 1, Sampler: "euler", ComputeMB: 1500, Tune: GenTune{Guidance: 2.5},
	},
	{
		ID: "qwen-image-edit-2509-q4", Label: "Qwen Image Edit 2509 (Q4)", Kind: genImage, Input: inputRequired, Untried: true, MinBuild: 563,
		About:   "Changes a picture you add, text in it included. Open license. Needs a 16 GB card and about 8 GB of system RAM.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/Qwen/Qwen-Image-Edit-2509",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "QuantStack/Qwen-Image-Edit-2509-GGUF", Match: "Qwen-Image-Edit-2509-Q4_K_M.gguf", Bytes: 12_460 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/Qwen-Image", Match: "qwen_image_vae.safetensors", Bytes: 242 << 20, Aux: true},
			{Flag: "--llm", Repo: "mradermacher/Qwen2.5-VL-7B-Instruct-GGUF", Match: "Qwen2.5-VL-7B-Instruct.Q4_K_M.gguf", Bytes: 4_466 << 20, Aux: true},
			{Flag: "--llm_vision", Repo: "mradermacher/Qwen2.5-VL-7B-Instruct-GGUF", Match: "Qwen2.5-VL-7B-Instruct.mmproj-Q8_0.gguf", Bytes: 814 << 20, Aux: true},
		},
		Size: 1024, Steps: 20, CFG: 4, Sampler: "euler", Negative: true, ComputeMB: 1500, Tune: GenTune{FlowShift: 3},
	},
	{
		ID: "minimax-h3-image-q4", Label: "MiniMax H3 Image (Q4)", Kind: genImage, Untried: true, MinBuild: 1088,
		About:   "Large pictures, 2048 by 2048, in 6 steps; smaller ones come out grainy. Needs a 24 GB card and about 20 GB of system RAM for the text encoder.",
		License: "MiniMax H3 Image community license", LicenseURL: "https://huggingface.co/MiniMaxAI/MiniMax-H3-Image/blob/main/LICENSE", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "unsloth/MiniMax-H3-Image-GGUF", Match: "minimax_h3_image_pruned-Q4_K_M.gguf", Bytes: 12_132 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/MiniMax-H3-Image", Match: "minimax_h3_image_vae_fp16.safetensors", Bytes: 1_114 << 20, Aux: true},
			miniMaxH3LLM,
		},
		Size: 2048, Steps: 6, CFG: 1, Sampler: "euler", ComputeMB: 1000,
		Tune: GenTune{VAETiling: true, Sigmas: []float64{1, 0.9675236940383911, 0.8875485062599182, 0.75, 0.5327739119529724, 0.23200887441635132, 0}},
	},
	{
		ID: "wan22-ti2v-5b-q8", Label: "Wan 2.2 5B (Q8)", Kind: genVideo, Input: inputOptional, Untried: true, MinBuild: 578,
		About:   "Clips at 24 frames a second from a prompt. Better than Wan 2.1 1.3B and fits a 12 GB card. Expect many minutes per clip.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/Wan-AI/Wan2.2-TI2V-5B",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "unsloth/Wan2.2-TI2V-5B-GGUF", Match: "Wan2.2-TI2V-5B-Q8_0.gguf", Bytes: 5_150 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/Wan_2.2_ComfyUI_Repackaged", Match: "wan2.2_vae.safetensors", Bytes: 1_344 << 20, Aux: true},
			umt5XXL,
		},
		Size: 832, Height: 480, Frames: 49, FPS: 24, Steps: 20, CFG: 5, Sampler: "euler", Negative: true, ComputeMB: 150, Tune: GenTune{FlowShift: 5, VAETiling: true},
	},
	{
		ID: "wan22-t2v-a14b-q4", Label: "Wan 2.2 text-to-video A14B (Q4)", Kind: genVideo, Untried: true, MinBuild: 578,
		About:   "The large Wan 2.2: two 14B models that take turns. Best clips of the Wan family. Needs a 16 GB card and about 24 GB of system RAM.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/Wan-AI/Wan2.2-T2V-A14B",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "QuantStack/Wan2.2-T2V-A14B-GGUF", Match: "Wan2.2-T2V-A14B-LowNoise-Q4_K_M.gguf", Bytes: 9_203 << 20},
			{Flag: highNoiseFlag, Repo: "QuantStack/Wan2.2-T2V-A14B-GGUF", Match: "Wan2.2-T2V-A14B-HighNoise-Q4_K_M.gguf", Bytes: 9_203 << 20, Aux: true}, // only one of the two works at a time
			{Flag: "--vae", Repo: "Comfy-Org/Wan_2.1_ComfyUI_repackaged", Match: "wan_2.1_vae.safetensors", Bytes: 242 << 20, Aux: true},
			umt5XXL,
		},
		Size: 832, Height: 480, Frames: 33, FPS: 16, Steps: 20, CFG: 3, Sampler: "euler", Negative: true, ComputeMB: 200, Tune: GenTune{FlowShift: 12},
	},
	{
		ID: "wan22-i2v-a14b-q4", Label: "Wan 2.2 image-to-video A14B (Q4)", Kind: genVideo, Input: inputRequired, Untried: true, MinBuild: 578,
		About:   "Brings a picture to life: add it as the first frame and describe what happens. Two 14B models that take turns. Needs a 16 GB card and about 24 GB of system RAM.",
		License: "Apache-2.0", LicenseURL: "https://huggingface.co/Wan-AI/Wan2.2-I2V-A14B",
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "QuantStack/Wan2.2-I2V-A14B-GGUF", Match: "Wan2.2-I2V-A14B-LowNoise-Q4_K_M.gguf", Bytes: 9_204 << 20},
			{Flag: highNoiseFlag, Repo: "QuantStack/Wan2.2-I2V-A14B-GGUF", Match: "Wan2.2-I2V-A14B-HighNoise-Q4_K_M.gguf", Bytes: 9_204 << 20, Aux: true},
			{Flag: "--vae", Repo: "Comfy-Org/Wan_2.1_ComfyUI_repackaged", Match: "wan_2.1_vae.safetensors", Bytes: 242 << 20, Aux: true},
			umt5XXL,
		},
		Size: 832, Height: 480, Frames: 33, FPS: 16, Steps: 20, CFG: 3.5, Sampler: "euler", Negative: true, ComputeMB: 200, Tune: GenTune{FlowShift: 5},
	},
	{
		ID: "hunyuan-video-15-q4", Label: "HunyuanVideo 1.5 (Q4)", Kind: genVideo, Untried: true, MinBuild: 788,
		About:   "Tencent's 8B video model at 480p. Fits a 12 GB card with the text encoders in system RAM. Expect many minutes per clip.",
		License: "Tencent Hunyuan Community license", LicenseURL: "https://github.com/Tencent-Hunyuan/HunyuanVideo-1.5/blob/master/LICENSE", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "jayn7/HunyuanVideo-1.5_T2V_480p-GGUF", Match: "hunyuanvideo1.5_480p_t2v-Q4_K_M.gguf", Bytes: 4_855 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/HunyuanVideo_1.5_repackaged", Match: "hunyuanvideo15_vae_fp16.safetensors", Bytes: 2_404 << 20, Aux: true},
			{Flag: "--llm", Repo: "mradermacher/Qwen2.5-VL-7B-Instruct-GGUF", Match: "Qwen2.5-VL-7B-Instruct.Q4_K_M.gguf", Bytes: 4_466 << 20, Aux: true},
			{Flag: "--t5xxl", Repo: "Comfy-Org/HunyuanVideo_1.5_repackaged", Match: "byt5_small_glyphxl_fp16.safetensors", Bytes: 418 << 20, Aux: true},
		},
		Size: 832, Height: 480, Frames: 49, FPS: 24, Steps: 20, CFG: 6, Sampler: "euler", Negative: true, ComputeMB: 200, Tune: GenTune{FlowShift: 9, VAETiling: true},
	},
	{
		ID: "minimax-h3-q4", Label: "MiniMax H3 (Q4)", Kind: genVideo, Untried: true, MinBuild: 812,
		About:   "Clips with sound at 24 frames a second. Needs a 16 to 24 GB card and about 32 GB of system RAM.",
		License: "MiniMax H3 community license", LicenseURL: "https://huggingface.co/MiniMaxAI/MiniMax-H3/blob/main/LICENSE", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "leejet/MiniMax-H3-GGUF", Match: "minimax_h3_fl2va_pruned-Q4_K_M.gguf", Bytes: 10_892 << 20},
			{Flag: "--vae", Repo: "Comfy-Org/MiniMax-H3", Match: "minimax_h3_video_vae_fp16.safetensors", Bytes: 4_967 << 20, Aux: true},
			{Flag: "--audio-vae", Repo: "Comfy-Org/MiniMax-H3", Match: "minimax_h3_audio_vae_fp32.safetensors", Bytes: 577 << 20, Aux: true},
			miniMaxH3LLM,
		},
		Size: 864, Height: 480, Frames: 56, FPS: 24, Steps: 20, CFG: 1, Sampler: "euler", ComputeMB: 200, Tune: GenTune{VAETiling: true},
	},
	{
		ID: "ltx-25-distilled-q4", Label: "LTX 2.5 distilled (Q4)", Kind: genVideo, Untried: true, MinBuild: 833,
		About:   "Clips with sound in 8 steps, quick for its size. Needs a 16 GB card and about 36 GB of system RAM: its text encoder comes as one 26 GB file.",
		License: "LTX 2.x community license", LicenseURL: "https://github.com/Lightricks/LTX-2/blob/main/LICENSE-2_x", Restricted: true,
		Files: []ImageFileDef{
			{Flag: "--diffusion-model", Repo: "unsloth/LTX-2.5-GGUF", Match: "distilled/ltx-2.5-22b-distilled-Q4_K_M.gguf", Bytes: 12_955 << 20},
			{Flag: "--vae", Repo: "unsloth/LTX-2.5-GGUF", Match: "ltx-2.5-video-vae-conv-bf16.safetensors", Bytes: 1_385 << 20, Aux: true},
			{Flag: "--audio-vae", Repo: "unsloth/LTX-2.5-GGUF", Match: "ltx-2.5-audio-vae-bf16.safetensors", Bytes: 348 << 20, Aux: true},
			{Flag: "--llm", Repo: "unsloth/LTX-2.5-GGUF", Match: "gemma4-12b-with-proj-ltx-2.5-bf16.safetensors", Bytes: 25_047 << 20, Aux: true},
		},
		Size: 768, Height: 512, Frames: 49, FPS: 24, Steps: 8, CFG: 1, Sampler: "euler", ComputeMB: 200, Tune: GenTune{VAETiling: true},
	},
}

// highNoiseFlag takes the second model of a pair that takes turns (Wan 2.2 A14B).
const highNoiseFlag = "--high-noise-diffusion-model"

// Encoders and VAEs that several models share. Each model's folder holds its own copy.
var (
	flux2VAE     = ImageFileDef{Flag: "--vae", Repo: "Comfy-Org/flux2-klein-4B", Match: "flux2-vae.safetensors", Bytes: 321 << 20, Aux: true}
	qwen21VAE    = ImageFileDef{Flag: "--vae", Repo: "Comfy-Org/Qwen-Image-2.1", Match: "qwen_image_2.1_vae_bf16.safetensors", Bytes: 644 << 20, Aux: true}
	qwen3VL8B    = ImageFileDef{Flag: "--llm", Repo: "Qwen/Qwen3-VL-8B-Instruct-GGUF", Match: "Qwen3VL-8B-Instruct-Q4_K_M.gguf", Bytes: 4_795 << 20, Aux: true}
	umt5XXL      = ImageFileDef{Flag: "--t5xxl", Repo: "city96/umt5-xxl-encoder-gguf", Match: "umt5-xxl-encoder-Q8_0.gguf", Bytes: 5_763 << 20, Aux: true}
	miniMaxH3LLM = ImageFileDef{Flag: "--llm", Repo: "leejet/MiniMax-H3-GGUF", Match: "qwen3vl_32b_minimax_h3-Q4_K_M.gguf", Bytes: 17_374 << 20, Aux: true}
)

// imageModel finds a catalog entry.
func imageModel(id string) *ImageModelDef {
	for i := range imageCatalog {
		if imageCatalog[i].ID == id {
			return &imageCatalog[i]
		}
	}
	return nil
}

const (
	genOverheadBytes = 500 << 20
	maxGenSide       = 2048
	minGenSide       = 256
	maxVideoSide     = 1280
	maxVideoFrames   = 129
)

// videoLatentFrames is how many latent frames a clip of n frames has (4 frames per latent, plus one).
func videoLatentFrames(frames int) int {
	if frames < 1 {
		return 1
	}
	return (frames-1)/4 + 1
}

// estimateGen returns the memory a generation needs: full with everything in
// GPU memory, and gpu with the text encoders and VAE waiting in system RAM.
// observed, when above zero, is a compute buffer a node measured on a real run
// at about this size and replaces the per-megapixel guess. It covers pictures
// (frames 0) and clips: for a clip the compute buffer also grows with the
// number of latent frames.
func estimateGen(d *ImageModelDef, w, h, frames int, observed int64) (full, gpu int64) {
	total, aux := d.Bytes()
	compute := observed
	if compute <= 0 {
		mp := float64(w) * float64(h) / 1e6
		if mp < 0.25 {
			mp = 0.25
		}
		if frames > 0 {
			mp *= float64(videoLatentFrames(frames))
		}
		compute = int64(float64(d.ComputeMB) * mp * (1 << 20))
	}
	gpu = total - aux + compute + genOverheadBytes
	full = total + compute + genOverheadBytes
	return
}

// genFit classifies the model on a node with the given memory (the same levels
// as LLMs: fitVRAM, fitSplit, fitRAM, fitNo), for pictures (frames 0) and clips.
// offload reports that the node has to keep the text encoders and VAE in system
// RAM (--offload-to-cpu).
func genFit(d *ImageModelDef, w, h, frames int, observed, vram, ram int64) (fit string, offload bool) {
	full, gpu := estimateGen(d, w, h, frames, observed)
	_, aux := d.Bytes()
	usableVRAM := vram * 92 / 100
	usableRAM := ram * 75 / 100
	switch {
	case vram > 0 && full <= usableVRAM:
		return fitVRAM, false
	case vram > 0 && gpu <= usableVRAM && aux <= usableRAM:
		return fitSplit, true
	case vram == 0 && full <= usableRAM:
		return fitRAM, false
	}
	return fitNo, false
}

// sdVariant picks the stable-diffusion.cpp build for a node. The project ships
// Linux x86-64 (CPU and Vulkan), Windows x64 (CPU and Vulkan) and a macOS build;
// there is no Linux ARM or Windows ARM build.
func sdVariant(h *Hello) (variant, note string) {
	if h == nil {
		return "", "unknown node"
	}
	hasGPU := false
	for _, g := range h.GPUs {
		if g.Vendor != "apple" {
			hasGPU = true
		}
	}
	if v := buildForMissingGPU(h, h.SDRuntime); v != "" {
		return v, ""
	}
	switch h.OS {
	case "linux":
		if h.Arch != "amd64" {
			return "", "stable-diffusion.cpp has no Linux build for this CPU"
		}
		if hasGPU && h.VulkanAvailable {
			return "linux-x64-vulkan", ""
		}
		if hasGPU {
			return "linux-x64-cpu", "GPU found but no Vulkan driver; install libvulkan1 and mesa-vulkan-drivers to use it"
		}
		return "linux-x64-cpu", ""
	case "windows":
		if h.Arch != "amd64" {
			return "", "stable-diffusion.cpp has no Windows build for this CPU"
		}
		if hasGPU {
			return "win-x64-vulkan", ""
		}
		return "win-x64-cpu", ""
	case "darwin":
		return "macos", ""
	}
	return "", "unsupported OS"
}

// sdAssetMatch says whether a release file is the stable-diffusion.cpp build for
// variant. Names look like sd-master-<sha>-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip,
// sd-master-<sha>-bin-win-vulkan-x64.zip and sd-master-<sha>-bin-Darwin-macOS-15-arm64.zip.
func sdAssetMatch(name, variant string) bool {
	n := strings.ToLower(name)
	if !strings.HasPrefix(n, "sd-") || !strings.HasSuffix(n, ".zip") || !strings.Contains(n, "-bin-") ||
		strings.Contains(n, "rocm") || strings.Contains(n, "cuda") || strings.Contains(n, "cudart") {
		return false
	}
	switch variant {
	case "linux-x64-vulkan":
		return strings.Contains(n, "-bin-linux-") && strings.HasSuffix(n, "-x86_64-vulkan.zip")
	case "linux-x64-cpu":
		return strings.Contains(n, "-bin-linux-") && strings.HasSuffix(n, "-x86_64.zip")
	case "win-x64-vulkan":
		return strings.Contains(n, "-bin-win-") && strings.HasSuffix(n, "-vulkan-x64.zip")
	case "win-x64-cpu":
		return strings.Contains(n, "-bin-win-") && strings.HasSuffix(n, "-cpu-x64.zip")
	case "macos":
		return strings.Contains(n, "-bin-darwin-")
	}
	return false
}

// GenArg is one model file on the sd-server command line.
type GenArg struct {
	Flag string `json:"flag"`
	File string `json:"file"` // file name inside the model folder
}

// GenSpec is the spec of a job with kind "generate" (image or video).
type GenSpec struct {
	Kind     string   `json:"kind"`
	Model    string   `json:"model"` // catalog ID
	Dir      string   `json:"dir"`   // model folder on the node
	Files    []GenArg `json:"files"`
	Offload  bool     `json:"offload,omitempty"`
	Prompt   string   `json:"prompt"`
	Negative string   `json:"negative,omitempty"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	Steps    int      `json:"steps"`
	CFG      float64  `json:"cfg"`
	Sampler  string   `json:"sampler,omitempty"`
	Seed     int64    `json:"seed"` // -1 = random
	Threads  int      `json:"threads,omitempty"`
	Frames   int      `json:"frames,omitempty"` // video only
	FPS      int      `json:"fps,omitempty"`    // video only
	Tune     GenTune  `json:"tune"`
	Input    string   `json:"input,omitempty"` // base64 of the picture it starts from (gen_input.go)
}

// GenOutput is the result of a generate job.
type GenOutput struct {
	Seed         int64   `json:"seed"`
	Seconds      float64 `json:"seconds"`
	ComputeBytes int64   `json:"compute_bytes,omitempty"` // peak compute buffer sd-server reported, for the next estimate
	Format       string  `json:"format"`                  // file extension: png for pictures; webm, avi or webp for clips
}

// genExts are the file types a generation may be stored as, with their media types.
var genExts = map[string]string{"png": "image/png", "webm": "video/webm", "avi": "video/x-msvideo", "webp": "image/webp"}

// genExt cleans a node-reported format into a stored extension.
func genExt(kind, format string) string {
	if _, ok := genExts[format]; ok {
		return format
	}
	if kind == genVideo {
		return "webm"
	}
	return "png"
}

func (s *GenSpec) validate() error {
	if err := validInput(s.Input); err != nil {
		return err
	}
	if strings.TrimSpace(s.Prompt) == "" {
		return fmt.Errorf("the prompt is empty")
	}
	if utf8.RuneCountInString(s.Prompt) > 4000 || utf8.RuneCountInString(s.Negative) > 4000 {
		return fmt.Errorf("the prompt is too long")
	}
	maxSide := maxGenSide
	if s.Kind == genVideo {
		maxSide = maxVideoSide
		if s.Frames < 5 || s.Frames > maxVideoFrames {
			return fmt.Errorf("a clip needs 5 to %d frames", maxVideoFrames)
		}
		if s.FPS < 4 || s.FPS > 60 {
			return fmt.Errorf("frames per second must be 4 to 60")
		}
	}
	if s.Width < minGenSide || s.Height < minGenSide || s.Width > maxSide || s.Height > maxSide || s.Width%8 != 0 || s.Height%8 != 0 {
		return fmt.Errorf("the size must be %d to %d pixels each way, in steps of 8", minGenSide, maxSide)
	}
	if s.Steps < 1 || s.Steps > 150 {
		return fmt.Errorf("steps must be 1 to 150")
	}
	if s.CFG < 0 || s.CFG > 30 {
		return fmt.Errorf("guidance must be 0 to 30")
	}
	if !validSampler(s.Sampler) {
		return fmt.Errorf("unknown sampler %q", s.Sampler)
	}
	if t := s.Tune; t.FlowShift < 0 || t.FlowShift > 1000 || t.Guidance < 0 || t.Guidance > 100 || len(t.Sigmas) > 151 || !validGenScheduler(t.Scheduler) {
		return fmt.Errorf("bad model settings: update this node's Outpost")
	}
	if len(s.Files) == 0 {
		return fmt.Errorf("the model has no files: remove it and add it again")
	}
	for _, f := range s.Files {
		if !validGenFlag(f.Flag) || !validName(f.File) {
			return fmt.Errorf("bad model file %q", f.File)
		}
	}
	return nil
}

var genSamplers = []string{"", "euler", "euler_a", "heun", "dpm2", "dpm++2m", "dpm++2mv2", "dpm++2s_a", "lcm", "er_sde"}

func validSampler(s string) bool {
	for _, k := range genSamplers {
		if s == k {
			return true
		}
	}
	return false
}

func validGenScheduler(s string) bool { return s == "" || s == "discrete" || s == "logit_normal" }

// genFlags are the model-file arguments a spec may carry. Nothing else reaches the command line.
var genFlags = map[string]bool{
	"-m": true, "--diffusion-model": true, "--vae": true, "--clip_l": true, "--clip_g": true,
	"--t5xxl": true, "--llm": true, "--clip_vision": true, "--taesd": true,
	// Known since featGenTune: an older node refuses them.
	highNoiseFlag: true, "--llm_vision": true, "--tokenizer": true, "--audio-vae": true,
}

func validGenFlag(f string) bool { return genFlags[f] }

// sdServerArgs builds the sd-server command line for a spec. modelDir is the
// absolute model folder on the node; only file names from the node's own manifest reach here.
func sdServerArgs(spec GenSpec, modelDir string, port int) []string {
	args := []string{"--listen-ip", "127.0.0.1", "--listen-port", fmt.Sprint(port)}
	files := append([]GenArg(nil), spec.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Flag < files[j].Flag })
	for _, f := range files {
		args = append(args, f.Flag, path.Join(modelDir, f.File))
	}
	if spec.Kind == genVideo {
		args = append(args, sdVideoModeArgs()...)
	}
	if spec.Offload {
		args = append(args, "--offload-to-cpu")
	}
	if spec.Threads > 0 {
		args = append(args, "-t", fmt.Sprint(spec.Threads))
	}
	return args
}

// notModelFile says a repository file is never a model file: documentation, metadata,
// previews and scripts (a repository may carry a preview picture named like its quantisation).
func notModelFile(lowerPath string) bool {
	for _, ext := range []string{".md", ".json", ".txt", ".gitattributes", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".mp4", ".webm", ".py", ".yaml", ".yml"} {
		if strings.HasSuffix(lowerPath, ext) {
			return true
		}
	}
	return false
}

// pickRepoFile finds the file a catalog entry means among a repository's files.
// An exact base name (case-insensitive) wins; otherwise the match must be part of
// exactly one path. Several candidates are an error rather than a guess.
func pickRepoFile(paths []string, match string) (string, error) {
	m := strings.ToLower(match)
	if slices.Contains(paths, match) {
		return match, nil // the whole path, which also names a file that is no model by itself (a tokenizer.json)
	}
	if strings.Contains(m, "/") { // a whole path, looked for among the files a node stored: they have no folders
		m = path.Base(m)
		if i := slices.IndexFunc(paths, func(p string) bool { return strings.ToLower(p) == m }); i >= 0 {
			return paths[i], nil
		}
	}
	var exact, part []string
	for _, p := range paths {
		lp := strings.ToLower(p)
		if notModelFile(lp) {
			continue
		}
		if path.Base(lp) == m {
			exact = append(exact, p)
		} else if strings.Contains(lp, m) {
			part = append(part, p)
		}
	}
	switch {
	case len(exact) == 1:
		return exact[0], nil
	case len(exact) > 1:
		return "", fmt.Errorf("%d files named %s", len(exact), match)
	case len(part) == 1:
		return part[0], nil
	case len(part) == 0:
		return "", fmt.Errorf("no file matching %q", match)
	}
	return "", fmt.Errorf("%d files match %q (%s)", len(part), match, strings.Join(part, ", "))
}

// sdVideoModeArgs are extra sd-server arguments for a video model. sd-server needs none: it tells from the model that it
// makes video, and it refuses the "-M vid_gen" of the command line program sd-cli, which Outpost passed until
// December 2026 (checked with build 1352). OUTPOST_SD_VIDEO_ARGS adds some for a build that wants them.
func sdVideoModeArgs() []string {
	v := strings.TrimSpace(os.Getenv("OUTPOST_SD_VIDEO_ARGS"))
	if v == "none" {
		return nil
	}
	return strings.Fields(v)
}
