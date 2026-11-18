package releases

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"strings"
)

// The package feed is the integrations table Setup installs (InstalledTableName)
// published on the web for every computer: the same document, with each
// row's installer address and publisher. OpenAbstractions' release step signs
// the exact bytes with the release key (SignFeed) and publishes the document
// at FeedAddress and the signature, in hex, at FeedSignatureAddress.
const (
	FeedAddress          = "https://openabstractions.github.io/feed/releases.json"
	FeedSignatureAddress = FeedAddress + ".sig"
	// FeedLimit bounds the document and FeedSignatureLimit its signature.
	FeedLimit          = 1 << 20
	FeedSignatureLimit = 1 << 10
)

// feedKeyHex is the release key's public half, in hex. Empty until the
// release step holds its key: no feed verifies then.
const feedKeyHex = ""

// ErrFeedSignature is a feed whose signature does not verify under the
// release key, or a build that holds no release key.
var ErrFeedSignature = errors.New("the package feed's signature does not verify")

// FeedKey is the release key the feed verifies with, nil when the build
// holds none.
func FeedKey() ed25519.PublicKey {
	key, err := hex.DecodeString(feedKeyHex)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil
	}
	return key
}

// SignFeed is the release step's signature of a feed document, in hex.
func SignFeed(doc []byte, key ed25519.PrivateKey) []byte {
	return []byte(hex.EncodeToString(ed25519.Sign(key, doc)))
}

// VerifyFeed checks the hex signature sig of doc under key and reads the
// document's release and rows. A malformed row is left out with a log line.
func VerifyFeed(doc, sig []byte, key ed25519.PublicKey) (release string, rows []Row, err error) {
	raw, err := hex.DecodeString(strings.TrimSpace(string(sig)))
	if len(key) != ed25519.PublicKeySize || err != nil || len(raw) != ed25519.SignatureSize || len(doc) > FeedLimit || !ed25519.Verify(key, doc, raw) {
		return "", nil, ErrFeedSignature
	}
	return parseRows(FeedAddress, doc)
}
