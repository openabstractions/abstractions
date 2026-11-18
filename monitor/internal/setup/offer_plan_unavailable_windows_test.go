package setup

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A recorded journal that cannot be read at that moment leaves the recorded
// plan in use: no offer-only plan with a new ID takes its place.
func TestUnreadableRecordedJournalKeepsTheRecordedPlan(t *testing.T) {
	dir := t.TempDir()
	journal := Journal{Path: filepath.Join(dir, "plan.json")}
	offer, _ := catalogOffer(string(PyTorch), "flux2-klein-4b-compact")
	recorded, _ := recordedOfferPlan(PyTorch, offer)
	path := filepath.Join(dir, "model-pytorch-compact.json")
	if err := os.WriteFile(path, journal090(recorded), 0o600); err != nil {
		t.Fatal(err)
	}
	if plan := resolveOfferPlan(journal, PyTorch, offer); plan.ID != recorded.ID {
		t.Fatal("the readable approved journal lost its recorded plan")
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	held, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(held)
	if plan := resolveOfferPlan(journal, PyTorch, offer); plan.ID != recorded.ID {
		t.Fatalf("an unreadable journal gave plan %.16s in place of the recorded %.16s", plan.ID, recorded.ID)
	}
}
