// Command openabstractions-mcp is the OpenAbstractions MCP connector.
package main

import (
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func main() { connector.Main(product.Runtime{}) }
