package oasetup

import (
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The setup program's receipt features are the component table's rows marked
// receipt_feature, in the table's order.
func TestReceiptFeaturesMatchTheComponentTable(t *testing.T) {
	want := product.ReceiptFeatures()
	if len(want) != len(ReceiptFeatures) {
		t.Fatalf("receipt features %v, component table %v", ReceiptFeatures, want)
	}
	for i, f := range want {
		if got := ReceiptFeatures[i]; got != (receiptFeature{f.Feature, f.Key, f.Provider, f.Program}) {
			t.Errorf("receipt feature %d is %+v, component table %+v", i, got, f)
		}
	}
}
