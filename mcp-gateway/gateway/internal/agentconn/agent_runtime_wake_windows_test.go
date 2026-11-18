package agentconn

import (
	"strings"
	"testing"
)

func wakeTestEndpoint(t *testing.T) string {
	return `\\.\pipe\openabstractions-agentconn-wake-` + strings.ReplaceAll(t.Name(), "/", "-")
}
