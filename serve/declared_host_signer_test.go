package main

import "testing"

// A Windows key matches the held file's key; a publisher subject matches the
// held file's subject. Neither stands in for the other.
func TestDeclaredHostSignerMatchesItsOwnForm(t *testing.T) {
	const key = "authenticode-dn-sha256:a9cec3ad6811fea0ba15f22adabc730c5fc0bf918bdf21d8aa2ae7c679b2b937"
	const mac = "publisher:Q6L2SF6YDW/com.example.claude"
	for _, c := range []struct {
		name, signer, key, subject string
		want                       bool
	}{
		{"key", key, key, mac, true},
		{"key against a subject", key, "", key, false},
		{"subject", mac, key, mac, true},
		{"subject of another identifier", mac, key, "publisher:Q6L2SF6YDW/com.example.other", false},
		{"subject against a key", mac, mac, "", false},
		{"nothing read", mac, "", "", false},
	} {
		if got := declaredHostCarriesSigner(c.signer, c.key, c.subject); got != c.want {
			t.Errorf("%s: carries = %v, want %v", c.name, got, c.want)
		}
	}
	if validCataloguePublisherKey("Q6L2SF6YDW") || validCataloguePublisherKey("future-form:x") {
		t.Error("a bare team or an unknown form is kept as a publisher key")
	}
	if !validCataloguePublisherKey(key) || !validCataloguePublisherKey(mac) {
		t.Error("a key or a subject is refused as a publisher key")
	}
}
