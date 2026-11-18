package product

import "testing"

func TestPictureSetupNeedsComeFromTheCatalogOffer(t *testing.T) {
	download, lease := PictureSetupNeeds()
	if download != 20_706_035_068 || lease != 310*(1<<30)/10 {
		t.Fatalf("picture setup needs download %d lease %d", download, lease)
	}
}
