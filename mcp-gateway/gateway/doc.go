// Package gateway is the MCP projection of the OpenAbstractions API that every
// agent integration's helper links: OA's tools, the messages tools and
// reply-only turns on OA's tools.
// It is its own module, tagged with each core release, and builds with
// GOWORK=off against the published core modules alone.
//
// A host program supplies what names its own apps and engines:
//   - a Backend, built with NewOA, wrapped by the host's own backend for
//     messages, asks and app-model seams;
//   - AgentNames on that backend, the agent apps a person names as receivers;
//   - UseEngineFacts, the engine titles, installers and picture offer it ships;
//   - a ReplyOnlyGate over a ReplyOnlyTurn per inbox, with its own adapter's
//     lifecycle tools beside ReplyOnlyKeeps;
//   - WithParkedHostTool for a host tool that waits for its host while parked.
//
// chatlifetime keeps accepted chat operations with the MCP connection that
// started them; a host runs each connection inside chatlifetime.Run.
package gateway
