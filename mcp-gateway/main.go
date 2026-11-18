// Command openabstractions-mcp is the OpenAbstractions MCP connector.
package main

import (
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func main() {
	gateway.IntegrationTitle = releases.TitleOf
	connector.Main(product.Runtime{})
}
