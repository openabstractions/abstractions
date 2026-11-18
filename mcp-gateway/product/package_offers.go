package product

import (
	"encoding/json"
	"errors"
	"log"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// PackageModels is an engine package's models.json: its offers, and the
// identities earlier releases recorded for some of them as raw JSON by
// offer model. Other members, such as _about, are the package's notes.
type PackageModels struct {
	Offers     []registration.ModelOffer
	Identities map[string]json.RawMessage
}

// DecodePackageModels reads a models.json document. Its offers member is
// decoded as model offers; recorded_identities is kept as raw JSON for the
// reader that knows its shape. An offer with a source that names a
// credential is left out with one log line: the person who asks for a
// download chooses its credential.
func DecodePackageModels(raw []byte) (PackageModels, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return PackageModels{}, err
	}
	if len(members["offers"]) == 0 {
		return PackageModels{}, errors.New("models.json has no offers member")
	}
	list, err := registration.DecodeModelOffers([]byte(`{"offers":` + string(members["offers"]) + `}`))
	if err != nil {
		return PackageModels{}, err
	}
	var identities map[string]json.RawMessage
	if recorded := members["recorded_identities"]; len(recorded) > 0 {
		if err := json.Unmarshal(recorded, &identities); err != nil {
			return PackageModels{}, err
		}
	}
	offers := list.Offers[:0:0]
	for _, offer := range list.Offers {
		if OfferNamesCredential(offer) {
			log.Printf("models.json: the offer of %s names a credential in a source and is left out", offer.Model)
			continue
		}
		offers = append(offers, offer)
	}
	return PackageModels{Offers: offers, Identities: identities}, nil
}

// OfferNamesCredential reports an offer with a source that names a saved
// credential.
func OfferNamesCredential(offer registration.ModelOffer) bool {
	for _, file := range offer.Files {
		for _, source := range file.Sources {
			if source.Credential != "" {
				return true
			}
		}
	}
	return false
}
