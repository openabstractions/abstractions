package llamacpp

import (
	_ "embed"
	"errors"
	"slices"
	"strconv"

	kit "github.com/openabstractions/abstraction-provider-kit/go/llamacpp"
	"github.com/openabstractions/abstraction-provider-modelhost/go/engineargs"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/gguf"
)

// profileTable is llama-server's engine profile table by model family.
//
//go:embed engineprofile.json
var profileTable []byte

// Words are llama-server's words for the model host. It panics when the
// embedded profile table is out of bounds, which its tests prevent.
func Words() engineargs.Chat {
	profiles, err := engineargs.ReadProfiles(profileTable)
	if err != nil {
		panic(err)
	}
	return engineargs.Chat{Check: engineArguments, Shape: shape, Context: context, Launch: launch,
		PromptLayout: promptLayout, ForbiddenEnvironment: kit.ForbiddenEnvironment, Media: mediaPart, Profiles: profiles}
}

// shape reads --ctx-size, --parallel and --kv-unified from canonical options.
func shape(canonical []string) engineargs.Shape {
	var s engineargs.Shape
	for i := 0; i < len(canonical); i++ {
		switch canonical[i] {
		case "--kv-unified":
			s.Unified = true
		case "--ctx-size":
			if i+1 < len(canonical) {
				s.Context, s.HasContext = canonical[i+1], true
			}
		case "--parallel":
			if i+1 < len(canonical) {
				s.Parallel, s.HasParallel = canonical[i+1], true
			}
		}
		if takesValue(canonical[i]) {
			i++
		}
	}
	return s
}

// context maps a context plan onto --ctx-size and --parallel, then adds the
// table and draft settings the model file's parts call for, except those the
// person's own options set.
func context(canonical []string, window int64, slots int, parts gguf.Facts) []string {
	args := slices.Clone(canonical)
	flags := map[string]bool{}
	for i := 0; i < len(canonical); i++ {
		flags[canonical[i]] = true
		if takesValue(canonical[i]) {
			i++
		}
	}
	if window > 0 && !flags["--ctx-size"] {
		args = append(args, "--ctx-size", strconv.FormatInt(window, 10))
	}
	if slots > 0 && !flags["--parallel"] {
		args = append(args, "--parallel", strconv.Itoa(slots))
	}
	// Provider-owned optimization for a file with its own MTP draft
	// layer. The file's header decides: a fine-tune of the same family may
	// ship without the layer. No store supplies flags. An explicit
	// speculation mode keeps its entire operator choice.
	if parts.DraftLayers > 0 && !flags["--spec-type"] {
		args = append(args, "--spec-type", "draft-mtp")
		if !flags["--spec-draft-n-max"] {
			args = append(args, "--spec-draft-n-max", "3")
		}
	}
	// A per-layer token table (Qwen4's n-gram table, 20.5B values) is read
	// row by row from the model's mapping. llama.cpp's automatic mode keeps
	// it resident under --load-mode none on a device without mmap support,
	// such as the Radeon 8060S. An operator's own --lazy-mode keeps their
	// choice.
	if parts.RowTable && !flags["--lazy-mode"] {
		args = append(args, "--lazy-mode", "on")
	}
	return args
}

// launch is llama-server's command line. The provider names the engine's
// channel itself; --host and --port are never on the reviewed list, so no
// configured argument can open a network listener.
// llama-server serves its private channel when --host ends in ".sock" and
// ignores the port then. --no-webui keeps the bundled web UI off; the
// per-launch key in the environment closes every other route to callers
// without it.
func launch(l engineargs.Launch) []string {
	args := []string{"--model", l.Model, "--host", l.Endpoint, "--no-webui"}
	if l.Alias != "" {
		args = append(args, "--alias", l.Alias)
	}
	if l.Projector != "" {
		args = append(args, "--mmproj", l.Projector)
	}
	if l.Embeddings {
		args = append(args, "--embeddings")
	}
	args = append(args, placement(l.Resource, l.Size, l.Arguments)...)
	args = append(args, l.Arguments...)
	args = append(args, cacheArguments(l.Cache)...)
	if l.PromptSave != "" {
		args = append(args, "--slot-save-path", l.PromptSave)
	}
	return args
}

// cacheArguments are the prompt cache recipe's options.
func cacheArguments(c engineargs.Cache) []string {
	args := []string{"--cache-ram", strconv.Itoa(c.RAMMiB), "--ctx-checkpoints", strconv.Itoa(c.Checkpoints)}
	if c.PinsSlots {
		// Each request names its slot. llama-server then loads a prompt from
		// the one RAM cache all programs share whenever slot prompt
		// similarity is on, as it is by default; at 0 a named slot never
		// loads another partition's parked prompt.
		args = append(args, "--slot-prompt-similarity", "0")
	}
	if c.Reuse > 0 {
		args = append(args, "--cache-reuse", strconv.Itoa(c.Reuse))
	}
	if c.SlotPath != "" {
		args = append(args, "--slot-save-path", c.SlotPath)
	}
	if c.Slots > 0 {
		args = append(args, "--parallel", strconv.Itoa(c.Slots))
	}
	// Each engine step reads at most PrefillShare tokens of one prompt
	// beside the decoding slots' tokens.
	if c.PrefillShare > 0 {
		args = append(args, "--prefill-share", strconv.Itoa(c.PrefillShare))
	}
	return args
}

// promptLayoutFlags are the launch options that change what a saved slot
// holds: the KV cache types and the draft context.
var promptLayoutFlags = []string{"--cache-type-k", "--cache-type-v", "--spec-type"}

// promptLayout is the options of args that change what a saved slot holds,
// and whether the launch has a draft context.
func promptLayout(args []string) ([]string, bool) {
	values := map[string]string{}
	var layout []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--swa-full":
			layout = append(layout, args[i])
		case slices.Contains(promptLayoutFlags, args[i]) && i+1 < len(args):
			values[args[i]] = args[i+1]
			layout = append(layout, args[i]+"="+args[i+1])
			i++
		}
	}
	return layout, values["--spec-type"] != ""
}

// media is the provider kit's llama-server chat media policy.
var media = kit.Media{}

// mediaPart checks one chat content part against the kit's media policy.
func mediaPart(part any) (string, string, error) {
	err := media.Part(part)
	var refused *kit.MediaError
	if errors.As(err, &refused) {
		return map[string]string{kit.RefusedRemote: engineargs.MediaRemote, kit.RefusedFile: engineargs.MediaFile,
			kit.RefusedType: engineargs.MediaType}[refused.Reason], refused.Detail, err
	}
	return "", "", err
}
