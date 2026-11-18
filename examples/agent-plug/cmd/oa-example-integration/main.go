// Command oa-example-integration is the reference agent plug: package plug
// and the Host of example-agent. example-agent's settings start it as each
// chat's MCP server; OpenAbstractions starts it with --oa-instance.
// example.Home names example-agent's home folder.
package main

import (
	_ "embed"
	"os"

	example "github.com/openabstractions/abstractions/examples/agent-plug"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
)

//go:embed application-manifest.json
var application []byte

//go:embed panel-manifest.json
var panel []byte

func main() {
	self, _ := os.Executable()
	os.Exit(plug.Main(example.Host{Root: example.Home(), Plug: self}, application, panel))
}
