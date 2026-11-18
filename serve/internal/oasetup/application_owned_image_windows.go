package oasetup

func (h *HeldApplicationManifest) OwnedImage() OwnedApplicationImage {
	if h == nil {
		return OwnedApplicationImage{}
	}
	return OwnedApplicationImage{Program: h.Program, Code: h.Code, Proof: h.Proof, Pinned: h.Pinned, Recheck: h.HoldStrictly, Close: h.Close, Started: h.ShareDeletion}
}
