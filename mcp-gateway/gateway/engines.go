package gateway

import (
	"context"
	"strings"
	"sync/atomic"
)

// EngineFacts are the product facts of the engines the host's OA ships: their
// titles and installers, and the video and picture models Setup offers. They phrase
// refusals and setup offers only; the router and the runtime decide what is
// served. A host sets them once at start with UseEngineFacts. Without them
// refusals name a provider by its own name and the model list offers no
// video or picture set up.
type EngineFacts interface {
	// EngineTitle names an engine provider as the person knows it.
	EngineTitle(provider string) (string, bool)
	// EngineInstallerTitle names the installer that installs an engine.
	EngineInstallerTitle(engine string) (string, bool)
	// PictureEngineMissing reports an engine proved absent on this
	// computer; "" asks whether every picture engine is absent. An unknown
	// answer is false.
	PictureEngineMissing(engine string) bool
	// PictureSetupModel is the picture model Setup offers: its name, its
	// title and the engine that runs it.
	PictureSetupModel(ctx context.Context) (name, title, engine string, ok bool)
	// PictureSetupNeeds is that model's download and the bytes a launch
	// of it leases.
	PictureSetupNeeds(ctx context.Context) (download, lease int64)
	// VideoSetupModel is the video model Setup offers on this computer: its
	// name and title. ok is false where no reviewed video engine runs here.
	VideoSetupModel() (name, title string, ok bool)
	// VideoSetupNeeds is that model's download, the memory free for models
	// it needs and its measured preset times.
	VideoSetupNeeds() (download, need int64, presets []PresetTime)
}

type noEngineFacts struct{}

func (noEngineFacts) EngineTitle(string) (string, bool)          { return "", false }
func (noEngineFacts) EngineInstallerTitle(string) (string, bool) { return "", false }
func (noEngineFacts) PictureEngineMissing(string) bool           { return false }
func (noEngineFacts) PictureSetupModel(context.Context) (string, string, string, bool) {
	return "", "", "", false
}
func (noEngineFacts) PictureSetupNeeds(context.Context) (int64, int64) { return 0, 0 }
func (noEngineFacts) VideoSetupModel() (string, string, bool) {
	return "", "", false
}
func (noEngineFacts) VideoSetupNeeds() (int64, int64, []PresetTime) { return 0, 0, nil }

type engineFactsBox struct{ facts EngineFacts }

var hostEngineFacts atomic.Pointer[engineFactsBox]

// UseEngineFacts sets the host's engine facts for every server in this
// process. A nil value removes them.
func UseEngineFacts(facts EngineFacts) {
	if facts == nil {
		hostEngineFacts.Store(nil)
		return
	}
	hostEngineFacts.Store(&engineFactsBox{facts})
}

// engineFacts is the host's engine facts, or none.
func engineFacts() EngineFacts {
	if box := hostEngineFacts.Load(); box != nil {
		return box.facts
	}
	return noEngineFacts{}
}

// pictureSetupEngine finds the engine of Setup's picture offer by the
// model's name or title. Other models belong to their existing routes.
func pictureSetupEngine(ctx context.Context, model string) (title, engine string, ok bool) {
	name, title, engine, ok := engineFacts().PictureSetupModel(ctx)
	if ok && (strings.EqualFold(model, name) || strings.EqualFold(model, title)) {
		return title, engine, true
	}
	return "", "", false
}
