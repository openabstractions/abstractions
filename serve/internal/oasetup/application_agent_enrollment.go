package oasetup

import (
	"encoding/hex"
)

func AgentHex(v string, size int) bool {
	b, err := hex.DecodeString(v)
	return err == nil && len(b) == size && hex.EncodeToString(b) == v
}
