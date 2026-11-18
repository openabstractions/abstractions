package product

import (
	"context"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// GatewayEngines lends this package's engine tables to the gateway library
// (gateway.EngineFacts), which phrases refusals and setup offers with them.
type GatewayEngines struct{}

func (GatewayEngines) EngineTitle(provider string) (string, bool) { return EngineTitle(provider) }

func (GatewayEngines) EngineInstallerTitle(engine string) (string, bool) {
	installer, ok := EngineInstallerOf(engine)
	return installer.Title, ok
}

func (GatewayEngines) PictureEngineMissing(engine string) bool { return PictureEngineMissing(engine) }

func (GatewayEngines) PictureSetupModel(ctx context.Context) (name, title, engine string, ok bool) {
	name, title, engine = PictureSetupModel(ctx)
	return name, title, engine, name != ""
}

func (GatewayEngines) PictureSetupNeeds(ctx context.Context) (download, lease int64) {
	return PictureSetupNeeds(ctx)
}

func (GatewayEngines) VideoSetupModel() (name, title string, ok bool) { return videoSetupModel() }

func (GatewayEngines) VideoSetupNeeds() (download, need int64, presets []gateway.PresetTime) {
	return videoSetupNeeds()
}

// Runtime is the installed product as the openabstractions-mcp program reads
// it: the engine tables and the signer checks on program files.
type Runtime struct{ GatewayEngines }

func (Runtime) Signed(program string) bool { return Signed(program) }
