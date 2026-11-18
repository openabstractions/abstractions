package product

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"
)

// EngineOffersFile is the models.json an engine package's own installer
// placed outside its executable folder (rulings AI and AK), as the
// platform's installed-file record names it.
type EngineOffersFile struct {
	Engine  string // the engines.tsv id, which names the Download rows' provider
	Product string // the installed product that records the file
	Path    string
}

// EngineComponent is the Windows Installer component code of one named
// component of an engine package version: the name-based SHA-1 UUID of
// "<name>/<version>" in the namespace of the package's UpgradeCode. The
// package builder derives the same codes (installer/engines/build_engine.py
// engine_component): "offers" names the models.json and "program" the
// provider program. An invalid UpgradeCode gives "".
func EngineComponent(upgrade, name, version string) string {
	namespace, err := hex.DecodeString(strings.ReplaceAll(strings.Trim(upgrade, "{}"), "-", ""))
	if err != nil || len(namespace) != 16 {
		return ""
	}
	h := sha1.New()
	h.Write(namespace)
	h.Write([]byte(name + "/" + version))
	sum := h.Sum(nil)[:16]
	sum[6] = sum[6]&0x0f | 0x50
	sum[8] = sum[8]&0x3f | 0x80
	text := strings.ToUpper(hex.EncodeToString(sum))
	return "{" + text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:] + "}"
}
