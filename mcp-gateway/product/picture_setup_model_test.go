package product

import (
	"context"
	"testing"
)

// withoutInstalledPackages makes the test read the offers of the engine
// catalogue in the source, whatever packages this PC has installed.
func withoutInstalledPackages(t *testing.T) {
	priorFiles, priorRoots := installedOffersFiles, installedRoots
	t.Cleanup(func() { installedOffersFiles, installedRoots = priorFiles, priorRoots })
	installedOffersFiles = func(context.Context) ([]EngineOffersFile, error) { return nil, nil }
	installedRoots = func() []InstalledPackage { return nil }
}

// The picture offer keeps the name, title and sizes it had when the
// gateway named the model itself.
func TestPictureSetupNeedsComeFromTheCatalogOffer(t *testing.T) {
	withoutInstalledPackages(t)
	name, title, engine := PictureSetupModel(t.Context())
	if name != "z-image-turbo" || title != "Z-Image-Turbo" || engine != DiffusersModelsHost {
		t.Fatalf("picture setup model %q %q %q", name, title, engine)
	}
	download, lease := PictureSetupNeeds(t.Context())
	if download != 20_706_035_068 || lease != 310*(1<<30)/10 {
		t.Fatalf("picture setup needs download %d lease %d", download, lease)
	}
	if offer, ok := pictureSetupOffer(t.Context()); !ok || offer.Resources.Peak == nil || *offer.Resources.Peak != lease {
		t.Fatalf("the picture lease %d is not the offer's measured peak: %+v", lease, offer.Resources)
	}
}
