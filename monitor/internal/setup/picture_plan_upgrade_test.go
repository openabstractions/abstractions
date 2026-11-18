package setup

import "testing"

// The picture plans' IDs name the model journals and approvals that 0.9.0
// and 0.9.0.4 stored. Reading the plans from the package's declaration keeps
// every ID, so a prepared model stays prepared and nothing is asked again.
func TestPicturePlanIDsKeepTheStoredJournals(t *testing.T) {
	want := map[string]string{
		BF16ModelID:            "11e0b867586694b78900ab8ecba79f824b8370e7dd096a3fa71e1bf107ed5aeb",
		"user.Z-Image-Turbo":   "3f7db93ab9bc9076abcfd55d3ece366ab6d3c6564b3dbaee2e1b0372e1a035d8",
		"user.Qwen-Image-2512": "0b2c5837f855cf190f55b3956169deccaa8999bccc8d0f07babe4244824e9c5a",
	}
	got := map[string]string{BF16ModelID: ApprovedBF16Plan().ID}
	for _, p := range PictureModelChoices() {
		got[p.Model] = p.ID
	}
	if len(got) != len(want) {
		t.Fatalf("picture plans %v, want %v", got, want)
	}
	for model, id := range want {
		if got[model] != id {
			t.Errorf("%s plan ID %s, stored journals name %s", model, got[model], id)
		}
	}
}
