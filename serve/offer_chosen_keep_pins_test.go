package main

import "testing"

// The automatic keeps still pin every coding model file the former compiled
// model catalogue pinned, now read from the engine packages' offers.
func TestAutomaticKeepsPinTheFormerCatalogueFiles(t *testing.T) {
	former := []string{
		"sha256:f471cd0986419792f35f7f8459f710490375c91eec7960a3a72bbde8fd50b88b",
		"sha256:b860432fed533a378616651e9b5da6d5c675c0de2ab0a6cfebdcf3999c42ce2b",
		"sha256:412000bbbca3f164ba0912a88ee0b6e24758221f40274ca7c73871738c2276d5",
		"sha256:55983c5a75a1ab969824077b3bb3de4146e82a9234072b48ad4e8f92ad3fe9f1",
	}
	pins := compiledArchiveModelPins()
	for _, digest := range former {
		if !pins[digest] {
			t.Errorf("%s is no longer kept automatically", digest)
		}
	}
}

// The automatic keeps pin every file of the video package's offers,
// LTX-2.5's BF16 encoder among them.
func TestAutomaticKeepsPinTheVideoOffers(t *testing.T) {
	pins := compiledArchiveModelPins()
	for _, digest := range []string{
		"sha256:e268b018768e00fa987c128d76384f487f9cf2ac3e3bddb077b979224ded467a",
		"sha256:ef7243612fdae7a75cb4d5cee9433e81380675fb6c213bd98ae74a9cd16561d1",
	} {
		if !pins[digest] {
			t.Errorf("%s is no longer kept automatically", digest)
		}
	}
}
