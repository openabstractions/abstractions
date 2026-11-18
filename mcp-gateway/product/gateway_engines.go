package product

// GatewayEngines lends this package's engine tables to the gateway library
// (gateway.EngineFacts), which phrases refusals and setup offers with them.
type GatewayEngines struct{}

func (GatewayEngines) EngineTitle(provider string) (string, bool) { return EngineTitle(provider) }

func (GatewayEngines) EngineInstallerTitle(engine string) (string, bool) {
	installer, ok := EngineInstallerOf(engine)
	return installer.Title, ok
}

func (GatewayEngines) PictureEngineMissing(engine string) bool { return PictureEngineMissing(engine) }

func (GatewayEngines) PictureSetupModel() (name, title, engine string, ok bool) {
	name, title, engine = PictureSetupModel()
	return name, title, engine, true
}

// Runtime is the installed product as the openabstractions-mcp program reads
// it: the engine tables and the signer checks on program files.
type Runtime struct{ GatewayEngines }

func (Runtime) Signed(program string) bool { return Signed(program) }

func (Runtime) SameSignerAs(program, reference string) bool { return SameSignerAs(program, reference) }
