package sdcpp

import (
	"github.com/openabstractions/abstraction-provider-kit/go/sdcpp"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
)

// hummingbirdReview is the file review of Hummingbird-XT image to video,
// whose conditions add to the video addendum's (amendment 1 there).
const hummingbirdReview = "research/security-reviews/hummingbird-xt-i2v-files.md"

// ModelSets are the reviewed sd.cpp models, by name.
var ModelSets = []reviewed.ModelSet{fastWan22TI2V5B, hummingbirdXTI2V, LTX25, zImageTurbo}

// ModelSetNamed is the set of ModelSets named name.
func ModelSetNamed(name string) (reviewed.ModelSet, bool) {
	for _, s := range ModelSets {
		if s.Name == name {
			return s, true
		}
	}
	return reviewed.ModelSet{}, false
}

// ModelSetFor is the set named name that serves modality.
func ModelSetFor(modality, name string) (reviewed.ModelSet, bool) {
	s, ok := ModelSetNamed(name)
	return s, ok && s.Modality == modality
}

// ModelSetsFor are the sets that serve modality, in table order.
func ModelSetsFor(modality string) []reviewed.ModelSet {
	var out []reviewed.ModelSet
	for _, s := range ModelSets {
		if s.Modality == modality {
			out = append(out, s)
		}
	}
	return out
}

// zImageRevision is the upstream repository revision the picture set's
// files are pinned at.
const zImageRevision = "6fc90a3b1b653e935a0d175e260736de25b84df5"

// zImageFiles is the pinned revision's file root on Hugging Face.
const zImageFiles = "https://huggingface.co/Comfy-Org/z_image_turbo/resolve/" + zImageRevision

// zImageTurbo is Z-Image-Turbo for OA's sd.cpp build: the bf16
// transformer, the Qwen3 4B text encoder and the Flux VAE, the files
// another engine host's picture declaration lists for the same model. The
// distilled model makes a picture in nine steps at guidance 1, as Lemonade's
// reviewed preset for it does; sd.cpp's own defaults, twenty steps at
// guidance 7, run each step twice for the empty prompt and take about five
// times as long.
var zImageTurbo = reviewed.ModelSet{
	Name:     "user.Z-Image-Turbo",
	Title:    "Z-Image-Turbo",
	Modality: router.ProfileImage,
	Preset:   sdcpp.VideoPreset{Steps: 9, TxtCfg: 1},
	Review:   "research/security-reviews/stable-diffusion.cpp-master-843-462d675-oa.2.md",
	Files: []reviewed.VideoModelFile{
		{Name: "z_image_turbo_bf16.safetensors", Role: reviewed.RoleDiffusionModel, Size: 12309866400,
			SHA256:   "2407613050b809ffdff18a4ac99af83ea6b95443ecebdf80e064a79c825574a6",
			Source:   zImageFiles + "/split_files/diffusion_models/z_image_turbo_bf16.safetensors",
			Revision: zImageRevision, License: "Apache-2.0"},
		{Name: "qwen_3_4b.safetensors", Role: reviewed.RoleLLM, Size: 8044982048,
			SHA256:   "6c671498573ac2f7a5501502ccce8d2b08ea6ca2f661c458e708f36b36edfc5a",
			Source:   zImageFiles + "/split_files/text_encoders/qwen_3_4b.safetensors",
			Revision: zImageRevision, License: "Apache-2.0"},
		{Name: "ae.safetensors", Role: reviewed.RoleVAE, Size: 335304388,
			SHA256:   "afc8e28272cd15db3919bacdb6918ce9c1ed22e96cb12c4d5ed0fba823529e38",
			Source:   zImageFiles + "/split_files/vae/ae.safetensors",
			Revision: zImageRevision, License: "Apache-2.0"},
	},
}

// fastWanPreset is FastWan 2.2 TI2V 5B's preset: three DMD steps, no
// classifier-free guidance, Euler with the discrete schedule and flow shift
// 3 (stable-diffusion.cpp's documented Wan 2.2 TI2V 5B recipe), 24 fps,
// 832×480 for size auto, WebM.
var fastWanPreset = sdcpp.VideoPreset{Steps: 3, TxtCfg: 1, FlowShift: 3, SampleMethod: "euler", Scheduler: "discrete",
	FPS: 24, Width: 832, Height: 480, OutputFormat: sdcpp.FormatWebM, OutputCompression: 90}

// fastWan22TI2V5B is FastWan 2.2 TI2V 5B q8_0 with the umt5-xxl Q8_0
// encoder and the taew2_2 decoder, pinned by the video addendum's model
// table (metadata from the Hugging Face and GitHub APIs).
var fastWan22TI2V5B = reviewed.ModelSet{
	Modality: router.ProfileVideo,
	Name:     "fastwan2.2-ti2v-5b",
	Title:    "FastWan 2.2 5B",
	Review:   reviewed.VideoReview,
	// Without flash attention the diffusion model's attention at
	// 1280x704x121 passed 87 GB of commit and ran the device out of memory;
	// with it and a tiled decode the run peaked at 32.8 GB.
	Options:    []string{"--diffusion-fa", "--vae-tiling"},
	Preset:     fastWanPreset,
	Sizes:      [][2]int{{832, 480}, {480, 832}, {1280, 704}, {704, 1280}},
	MaxFrames:  121,
	MaxFPS:     30,
	FirstFrame: reviewed.FirstFrameOptional,
	Files: []reviewed.VideoModelFile{
		{Name: "FastWan2.2-TI2V-5B-q8_0.gguf", Role: reviewed.RoleDiffusionModel, Size: 5412844128,
			SHA256: "b62f50ff87c4dfa2910c6883d45015e05b709366581698b302e259e7f25c9208",
			Source: "https://huggingface.co/Green-Sky/FastWan2.2-TI2V-5B-FullAttn-GGUF", Revision: "3e8fe5537b1200654868aa24ea8d0f4012fb3a1e", License: "Apache-2.0"},
		umt5XXLEncoderQ8, taew22,
	},
}

// umt5XXLEncoderQ8 is the umt5-xxl encoder both Wan 2.2 TI2V 5B sets pass
// with --t5xxl (video addendum's model table).
var umt5XXLEncoderQ8 = reviewed.VideoModelFile{Name: "umt5-xxl-encoder-Q8_0.gguf", Role: reviewed.RoleT5XXL, Size: 6043068256,
	SHA256: "2521d4de0bf9e1cc6549866463ceae85e4ec3239bc6063f7488810be39033bbc",
	Source: "https://huggingface.co/city96/umt5-xxl-encoder-gguf", Revision: "b535255bee98c2b0a59ea7c0ae2dcd0c6657b3b7", License: "Apache-2.0"}

// taew22 is the tiny Wan 2.2 autoencoder both sets pass with --tae. Its
// SHA-256 was recorded from the approved download whose Git blob SHA-1
// matched the publisher's commit.
var taew22 = reviewed.VideoModelFile{Name: "taew2_2.safetensors", Role: reviewed.RoleTAE, Size: 22848048,
	SHA256:      "b84609b2a133d48434bd9636bfcb44bf05168dc436e2d3cecf26256faa1f5325",
	GitBlobSHA1: "9d0ef19504c0b918eb6a8efea1ed8596cf666400",
	Source:      "https://github.com/madebyollin/taehv/blob/011dfc2112197741c540e0bdd5b7b67bcc930771/safetensors/taew2_2.safetensors",
	Revision:    "011dfc2112197741c540e0bdd5b7b67bcc930771", License: "MIT"}

// hummingbirdPreset is AMD's Hummingbird-XT recipe as sd-server master-843
// runs it: three steps of the lcm sampler, which re-noises between steps as
// AMD's DMD backward simulation does, at guidance 1, on AMD's own sigma
// table (1, 0.9677, 0.9091: shift 10 at timesteps 1000, 750, 500;
// infer/run_i2v.sh at 929e90a2), 16 fps, 512x512, WebM. FlowShift is AMD's
// shift and goes unused beside the table.
var hummingbirdPreset = sdcpp.VideoPreset{Steps: 3, TxtCfg: 1, FlowShift: 10, SampleMethod: "lcm", Scheduler: "lcm",
	FPS: 16, Width: 512, Height: 512, OutputFormat: sdcpp.FormatWebM, OutputCompression: 90,
	Sigmas: []float64{1, 0.967742, 0.909091, 0}}

// hummingbirdXTI2V is AMD's Hummingbird-XT image-to-video transformer, the
// one a showcase app's Idea Clip runs, read where ASUS's AI store keeps it, with
// OA's pinned umt5-xxl encoder and the taew2_2 decoder (TurboVAED needs a
// Python engine), under the file review hummingbirdReview names and AMD's
// Responsible AI Use Policy.
var hummingbirdXTI2V = reviewed.ModelSet{
	Modality: router.ProfileVideo,
	Name:     "hummingbird-xt-i2v",
	Review:   hummingbirdReview,
	// Flash attention as for FastWan; 512x512 decodes without tiling.
	Options:    []string{"--diffusion-fa"},
	Preset:     hummingbirdPreset,
	Sizes:      [][2]int{{512, 512}},
	MaxFrames:  81,
	MaxFPS:     16,
	FirstFrame: reviewed.FirstFrameRequired,
	UsePolicy: reviewed.UsePolicy{Name: "AMD Responsible AI Use Policy", License: "Open RAIL-MS",
		URL: "https://github.com/AMD-AGI/HummingbirdXT/blob/929e90a26c2d023c89f4428aa43869c88817a55e/NOTICES"},
	Files: []reviewed.VideoModelFile{
		{Name: "diffusion_pytorch_model_i2v.safetensors", Role: reviewed.RoleDiffusionModel, Size: 9999659672,
			SHA256: "6937e10a78a130d5f3a4d44705db476d98af5932b3cad1e011180294ca2b8291",
			Source: "https://huggingface.co/amd/HummingbirdXT", Revision: "4d3bd2e3a8c96a189ed158ab74b575ec6a424d2c", License: "Apache-2.0",
			Locators: []string{"hummingbird/HM_2.2_5B/transformer_20251218/diffusion_pytorch_model_i2v.safetensors",
				"hm_2.2_5B/diffusion_pytorch_model.safetensors"}},
		umt5XXLEncoderQ8, taew22,
	},
}

// ltxReview is the launch review of LTX-2.5 on master-843, whose amendment
// 1 admits the set in this provider.
const ltxReview = "research/security-reviews/stable-diffusion.cpp-master-843-462d675-ltx-addendum.md"

// Hugging Face revisions of the LTX-2.5 files: the third-party Q8_0
// transformer and Lightricks' own repository, which is gated (a person's
// Hugging Face credential through OA credentials downloads it).
const (
	ltxGGUFRevision       = "9a5c1bed3ff27b5e5d055fc04e3ae884381c2343"
	ltxLightricksRevision = "5e6e71018ee1756ed329b697a7b4aedc934dfce9"
	ltxLicense            = "LTX-2 Community License"
)

// ltxUpscaler is the LTX-2.5 latent upscaler's name inside its folder.
const ltxUpscaler = "ltx-2.5-latent-spatial-upscaler-x2-bf16-1.0"

// ltxDistilledSigmas is Lightricks' distilled sigma table for eight steps,
// and ltxRefineSigmas its stage-2 table for the three refine steps at the
// upscaled size.
var (
	ltxDistilledSigmas = []float64{1, 0.99375, 0.9875, 0.98125, 0.975, 0.909375, 0.725, 0.421875, 0}
	ltxRefineSigmas    = []float64{0.909375, 0.725, 0.421875, 0}
)

// ltxPreset is the LTX-2.5 distilled recipe as research run 3c and 3d ran
// it: eight Euler steps at guidance 1 on the distilled sigma table, flow
// shift 2.37 (master-843's LTX default, which the runs used by passing
// none), 24 fps, WebM with the audio track. The quick preset is 512x512,
// the size auto reads (25 frames in 160 s). The quality preset is the
// two-stage 1280x704: generated at 640x352, upscaled x2 in latent space
// and refined three steps (121 frames in 903 s).
var ltxPreset = sdcpp.VideoPreset{Steps: 8, TxtCfg: 1, FlowShift: 2.37, SampleMethod: "euler", Scheduler: "ltx2",
	FPS: 24, Width: 512, Height: 512, OutputFormat: sdcpp.FormatWebM, OutputCompression: 90,
	Sigmas: ltxDistilledSigmas,
	Refine: []sdcpp.VideoRefine{{Width: 1280, Height: 704, Upscaler: ltxUpscaler, Steps: 3, Sigmas: ltxRefineSigmas}}}

// LTXGemmaQ8 is the LTX-2.5 Gemma 4 text encoder in Q8_0. The BF16 file
// aborts master-843 on Vulkan (its embedding table exceeds one Vulkan
// buffer; LTX addendum condition 3a). This file is the pinned sd-cli's
// `-M convert --type q8_0` of Lightricks' BF16 encoder, which Source and
// Revision name; the conversion takes about 109 s on the CPU.
var LTXGemmaQ8 = reviewed.VideoModelFile{Name: "gemma4-12b-with-proj-ltx-2.5-Q8_0.gguf", Role: reviewed.RoleLLM, Size: 15043601968,
	SHA256:   "0acd76d05ecf2c81a13d9b11885d4478a5c084cdc1a7841304a5063fe91cbe65",
	Source:   "https://huggingface.co/Lightricks/LTX-2.5/resolve/" + ltxLightricksRevision + "/text_encoders/gemma4-12b-with-proj-ltx-2.5-bf16.safetensors",
	Revision: ltxLightricksRevision, License: ltxLicense}

// LTXGemmaBF16 is the Lightricks BF16 encoder LTXGemmaQ8 is converted from.
var LTXGemmaBF16 = reviewed.VideoModelFile{Name: "gemma4-12b-with-proj-ltx-2.5-bf16.safetensors", Role: reviewed.RoleLLM, Size: 26263858182,
	SHA256:   "ef7243612fdae7a75cb4d5cee9433e81380675fb6c213bd98ae74a9cd16561d1",
	Source:   LTXGemmaQ8.Source,
	Revision: ltxLightricksRevision, License: ltxLicense}

// LTX25 is LTX-2.5 distilled, video with sound, on master-843 (LTX
// addendum and its amendment 1). Each file is pinned by size and SHA-256:
// the transformer's equals its LFS SHA-256 at the GGUF revision, and each
// Lightricks file's LFS pointer rebuilt from its SHA-256 and size equals
// the pointer blob at Lightricks' revision.
var LTX25 = reviewed.ModelSet{
	Modality: router.ProfileVideo,
	Name:     "ltx-2.5",
	Title:    "LTX-2.5 (video with sound)",
	Review:   ltxReview,
	// Flash attention in the transformer, and a decode tiled in space and
	// time: research runs 3c and 3d.
	Options:    []string{"--diffusion-fa", "--vae-tiling", "--temporal-tiling"},
	Preset:     ltxPreset,
	Sizes:      [][2]int{{512, 512}, {1280, 704}},
	MaxFrames:  121,
	MaxFPS:     24,
	FirstFrame: reviewed.FirstFrameNone,
	FrameStep:  8,
	// Run 3d peaked at 52.4 GB of engine commit; the limit leaves about
	// 20 percent above it.
	PeakBytes:   53 << 30,
	MemoryLimit: 64 << 30,
	UsePolicy: reviewed.UsePolicy{Name: "LTX-2 Community License Agreement", License: ltxLicense,
		URL: "https://huggingface.co/Lightricks/LTX-2.5/blob/" + ltxLightricksRevision + "/README.md"},
	// The quick preset and the two-stage quality preset.
	Timings: []reviewed.VideoTiming{{Width: 512, Height: 512, Frames: 25, Seconds: 160}, {Width: 1280, Height: 704, Frames: 121, Seconds: 903}},
	Files: []reviewed.VideoModelFile{
		{Name: "ltx-2.5-22b-distilled-transformer-Q8_0.gguf", Role: reviewed.RoleDiffusionModel, Size: 23604666752,
			SHA256:   "e268b018768e00fa987c128d76384f487f9cf2ac3e3bddb077b979224ded467a",
			Source:   "https://huggingface.co/vantagewithai/LTX-2.5-GGUF/resolve/" + ltxGGUFRevision + "/distilled/ltx-2.5-22b-distilled-transformer-Q8_0.gguf",
			Revision: ltxGGUFRevision, License: ltxLicense},
		LTXGemmaQ8,
		{Name: "ltx-2.5-video-vae-conv-bf16.safetensors", Role: reviewed.RoleVAE, Size: 1452269922,
			SHA256:   "685b06ee3d9b2039647698fc4ea33175112462fc374e2777312c907897dfce8d",
			Source:   "https://huggingface.co/Lightricks/LTX-2.5/resolve/" + ltxLightricksRevision + "/vae/ltx-2.5-video-vae-conv-bf16.safetensors",
			Revision: ltxLightricksRevision, License: ltxLicense},
		{Name: "ltx-2.5-audio-vae-bf16.safetensors", Role: reviewed.RoleAudioVAE, Size: 364866540,
			SHA256:   "c52733d37f6a7fb7949c3dc0fb468c6cb2169e4d836983a73babb9f0d54837a5",
			Source:   "https://huggingface.co/Lightricks/LTX-2.5/resolve/" + ltxLightricksRevision + "/vae/ltx-2.5-audio-vae-bf16.safetensors",
			Revision: ltxLightricksRevision, License: ltxLicense},
		{Name: ltxUpscaler + ".safetensors", Role: reviewed.RoleUpscaler, Size: 995778752,
			SHA256:   "eb5a71fe4068ee87ccdb1c3aa635e547ca76bd2d30ae20ae889f2c325c0677e8",
			Source:   "https://huggingface.co/Lightricks/LTX-2.5/resolve/" + ltxLightricksRevision + "/latent_upscale_models/" + ltxUpscaler + ".safetensors",
			Revision: ltxLightricksRevision, License: ltxLicense},
	},
}
