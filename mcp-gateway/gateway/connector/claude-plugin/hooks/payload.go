package hooks

import (
	"bytes"
	_ "embed"
	"encoding/json"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/catalogue"
)

//go:embed register.js
var register []byte

// ProjectRegister embeds generated metadata in plain Mod source, requiring
// no runtime file read or module-loader extension in Claude.
func ProjectRegister(source []byte) ([]byte, error) {
	templates, err := catalogue.WakePrompt()
	if err != nil {
		return nil, err
	}
	value, err := json.Marshal(templates)
	if err != nil {
		return nil, err
	}
	return bytes.Replace(source, []byte("__OA_MESSAGES_WAKE_PROMPT__"), value, 1), nil
}

// Register returns the producer's compiled module source.
func Register() []byte { return append([]byte(nil), register...) }
