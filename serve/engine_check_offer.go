package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// A package root check holds the files of an offer the words after -- name
// as Setup holds a person's picture models: hard links in a folder of the
// check's scratch folder, read as the picture store oa-picture by an
// inventoryd the check declares on its own runtime, as Setup declares
// oa-setup-picture. The store's configuration pins each file by the SHA-256
// the check computed to find the offer, so inventoryd reports each one by
// that digest without reading it again. The runtime's pass for held offers
// then writes the offer's recipe on the package's provider, as it does for
// an installed package.

// engineCheckOfferFolder is the folder of the check's scratch folder that
// holds the offer's files, and engineCheckOfferConfig its store
// configuration beside it.
const (
	engineCheckOfferFolder = "offer-files"
	engineCheckOfferConfig = "offer-store.json"
)

// heldCheckOffer is an offer of the root whose files the words after --
// name: the store configuration that pins them, and the words left for the
// provider.
type heldCheckOffer struct {
	offer  registration.ModelOffer
	config string
	words  []string
}

// offerFiles finds the first offer of facet whose every file is a file the
// words after -- name, by size and SHA-256, and holds its files in the
// check's picture store. Words that name such a file leave the provider's
// words; nil, nil when no offer matches.
func (r *rootCheck) offerFiles(facet registration.ProviderFacet) (*heldCheckOffer, error) {
	type named struct {
		path string
		size int64
	}
	var files []named
	for _, word := range r.rootWords {
		if info, err := os.Stat(word); err == nil && info.Mode().IsRegular() {
			abs, err := filepath.Abs(word)
			if err != nil {
				return nil, err
			}
			files = append(files, named{abs, info.Size()})
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	sums := map[string]string{}
	sum := func(path string) string {
		if s, ok := sums[path]; ok {
			return s
		}
		s, err := rootFileSHA256(path)
		if err != nil {
			s = ""
		}
		sums[path] = s
		return s
	}
	profiles := rootProfiles(facet.Services)
	for _, offer := range r.offers {
		onEngine := len(facet.Engines) == 0 || slices.ContainsFunc(facet.Engines, func(e registration.EngineFact) bool { return e.ID == offer.Engine })
		if !onEngine || !slices.ContainsFunc(offer.Modalities, func(m string) bool { return slices.Contains(profiles, m) }) || len(offer.Files) == 0 {
			continue
		}
		chosen := map[string]string{}
		for _, file := range offer.Files {
			digest := strings.TrimPrefix(strings.ToLower(file.Artifact.Digest), "sha256:")
			for _, f := range files {
				if f.size == file.Artifact.Size && sum(f.path) == digest {
					chosen[file.Artifact.Digest] = f.path
					break
				}
			}
		}
		if len(chosen) != len(offer.Files) {
			continue
		}
		return r.holdOffer(offer, chosen)
	}
	return nil, nil
}

// holdOffer links the files of offer, by digest in chosen, into the check's
// offer folder and writes the picture store's configuration, which pins
// each file by the offer's size and SHA-256.
func (r *rootCheck) holdOffer(offer registration.ModelOffer, chosen map[string]string) (*heldCheckOffer, error) {
	dir := filepath.Join(r.scratch, engineCheckOfferFolder)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var pins []source.PinnedFile
	// Each named file gets one link, under its own name; a second file of
	// that name from another folder is linked as <n>-<name>.
	linked := map[string]string{}
	var taken []string
	isTaken := func(name string) bool {
		return slices.ContainsFunc(taken, func(t string) bool { return fileid.SamePathName(t, name) })
	}
	for _, file := range offer.Files {
		from := chosen[file.Artifact.Digest]
		if _, done := linked[from]; done {
			continue
		}
		base := filepath.Base(from)
		name := base
		for n := 2; isTaken(name); n++ {
			name = fmt.Sprintf("%d-%s", n, base)
		}
		taken, linked[from] = append(taken, name), name
		// A link an earlier provider of the root made stays.
		to := filepath.Join(dir, name)
		if _, err := os.Lstat(to); errors.Is(err, os.ErrNotExist) {
			if err := hostModelFile(from, to, r.diagnostics); err != nil {
				return nil, err
			}
		}
		pins = append(pins, source.PinnedFile{Path: name, Size: file.Artifact.Size,
			SHA256: strings.TrimPrefix(strings.ToLower(file.Artifact.Digest), "sha256:"), Role: file.Role})
	}
	root, err := source.NewSetupInventoryRoot(dir, source.SetupPictureStore)
	if err != nil {
		return nil, fmt.Errorf("the check's picture store %s: %w", dir, err)
	}
	root.Files = pins
	raw, err := source.SetupInventoryRootConfig(root)
	if err != nil {
		return nil, fmt.Errorf("the check's picture store %s: %w", dir, err)
	}
	config := filepath.Join(r.scratch, engineCheckOfferConfig)
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		return nil, err
	}
	var words []string
	for _, word := range r.rootWords {
		abs, err := filepath.Abs(word)
		if err == nil && slices.ContainsFunc(offer.Files, func(f registration.OfferFile) bool { return identity.SamePathName(chosen[f.Artifact.Digest], abs) }) {
			continue
		}
		words = append(words, word)
	}
	return &heldCheckOffer{offer: offer, config: config, words: words}, nil
}

// offerStoreDeclaration is the inventoryd beside this command reading the
// check's picture store alone, declared as Setup declares oa-setup-picture.
func (r *rootCheck) offerStoreDeclaration(held *heldCheckOffer) (fwire.Declaration, error) {
	program := filepath.Join(filepath.Dir(r.self), oasetup.OaProgramFiles([]string{"inventoryd"})[0])
	if info, err := os.Stat(program); err != nil || !info.Mode().IsRegular() {
		return fwire.Declaration{}, fmt.Errorf("the check reads an offer's files with %s, beside this command, and there is none", program)
	}
	return fwire.Declaration{Name: setupPictureProviderName, Program: program,
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--config", held.config, "--config-roots-only"},
		Endpoint:  engineCheckPictureEndpoint(r.scratch), Transport: fwire.DeclarationTransportNative,
		Contracts: []string{storageInventorySource}, Guarantees: []string{}, Resources: []string{ResourceStore(source.SetupPictureStore)},
		Models: []string{}, Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider}, nil
}

// holdOn declares the check's picture store on the check's runtime.
func (r *rootCheck) holdOn(held *heldCheckOffer) error {
	d, err := r.offerStoreDeclaration(held)
	if err != nil {
		return err
	}
	ctx, done := r.w.call()
	defer done()
	return r.declareOn(ctx, d)
}

// engineCheckPictureEndpoint is the endpoint of the check's picture store:
// oa_check_picture_ and the first ten characters of its scratch folder's id.
// Provider endpoints are named per account, so the person's own picture
// store, oa_setup_picture, and every other check keep theirs.
func engineCheckPictureEndpoint(scratch string) string {
	id := filepath.Base(scratch)
	return "oa_check_picture_" + id[:min(len(id), 10)]
}
