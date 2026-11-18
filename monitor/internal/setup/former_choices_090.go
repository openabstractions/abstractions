package setup

// The Setup choice and package ids 0.9.0 and the 0.9.1 previews stored in
// Setup journals and plans. Setup keeps reading them so an update keeps the
// recorded picture engine; they stay until updates from 0.9.0 and the 0.9.1
// previews are no longer offered.
const (
	// PyTorch is the recorded picture engine's Setup choice id.
	PyTorch AppID = "pytorch"
	// pyTorchPackage is that engine package's engines.tsv id.
	pyTorchPackage = "pytorch"
)
