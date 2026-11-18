package product

// Provider names 0.9.0 and the 0.9.1 previews stored in registrations and
// Setup records. Setup reads them to recognise those records; they stay
// until updates from 0.9.0 and the 0.9.1 previews are no longer offered.
const (
	// Diffusers is the picture provider those releases declared.
	Diffusers = "pytorch-image"
	// DiffusersModelsHost is the same program as serve's models host
	// declares it.
	DiffusersModelsHost = "pytorch"
)
