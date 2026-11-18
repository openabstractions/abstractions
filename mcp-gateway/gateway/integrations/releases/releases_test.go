package releases

import "testing"

// An installed package of the newest fitting row's version with another
// product code, such as a preview build, needs that row; the row's own
// product code, an unknown one and a row without one need nothing.
func TestUpdateReplacesAnotherBuildOfTheSameVersion(t *testing.T) {
	const upgrade, release = "{8E0B8005-0E00-5720-9556-E5B984F15A96}", "{11111111-2222-3333-4444-555555555555}"
	table := []Release{
		{UpgradeCode: upgrade, Version: "0.9.0", MinCore: "0.9.0", CoreBelow: "0.9.1"},
		{UpgradeCode: upgrade, Version: "0.9.1", MinCore: "0.9.1", Installable: true, ProductCode: release},
	}
	if target, needed := Update(table, upgrade, "0.9.1", "{99999999-2222-3333-4444-555555555555}", "0.9.1"); !needed || target != 1 {
		t.Fatalf("another build of 0.9.1: target %d needed %v", target, needed)
	}
	for _, product := range []string{release, "{11111111-2222-3333-4444-555555555555}", ""} {
		if target, needed := Update(table, upgrade, "0.9.1", product, "0.9.1"); needed || target != -1 {
			t.Fatalf("installed product %q: target %d needed %v", product, target, needed)
		}
	}
	table[1].ProductCode = ""
	if _, needed := Update(table, upgrade, "0.9.1", "{99999999-2222-3333-4444-555555555555}", "0.9.1"); needed {
		t.Fatal("a row without a product code replaced the installed build")
	}
	if target, needed := Update(table, upgrade, "0.9.0", "{99999999-2222-3333-4444-555555555555}", "0.9.1"); !needed || target != 1 {
		t.Fatalf("0.9.0 on core 0.9.1: target %d needed %v", target, needed)
	}
}
