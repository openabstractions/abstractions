# Agent conformance

An agent plug connects an AI agent program to OpenAbstractions messaging. It is
a small Go program built from package
`github.com/openabstractions/abstractions/mcp-gateway/gateway/plug` and one type
you write. The reference plug is [examples/agent-plug](../../examples/agent-plug):
copy it and replace its Host.

## What you implement

`plug.Host`, seven methods that describe your program:

| Method | Answers |
|---|---|
| `Program` | where your program's executable is installed |
| `Running` | whether your program is open now |
| `TurnCommand` | the command that runs one turn in a chat, or hands it to your running program (`HandsOver`) |
| `ChatOf` | which chat a tool call came from, read from its MCP `_meta` |
| `Connection` | whether your program's settings start the plug |
| `UpdateConnection` | put the plug in your program's settings |
| `RemoveConnection` | take it out |

Your `main` embeds your two documents, the application manifest and the Panel
manifest, and calls `plug.Main(host, application, panel)`. The application
manifest's start arguments are `--oa-instance`. Your program's hooks call the
plug's tools `oa_chat_start` and `oa_chat_end` when a chat opens and closes, and
`oa_messages_person_turn` when the person types.

## The three levels

Rows are the capability rows of the agent interface ruling
(`decisions/RULING-2026-12-13-agent-interface.md`, section 3).

1. **Host.** `plugtest.Check(t, host, fixture)` checks your Host's methods
   against their doc comments, alone and from several goroutines. Run it in your
   module with `GOWORK=off go test ./...`.
2. **Plug program.** `oatest/agent` `CheckDocuments` checks your two documents,
   and `CheckHelper` starts your built plug as OpenAbstractions does. The
   reference plug's `TestReferencePlug` drives its Host and fixture program
   for rows 1–8, 12, 22 and 31, one case per row.
3. **Runtime.** `plugtest.RunContract(t, plugtest.ContractCase{...})` starts
   an OpenAbstractions program of your choice as an isolated runtime, registers
   your built plug, connects and enrolls it, and drives two chats of your
   program through the contract: a chat opens, a message reaches it, the
   closed chat is woken and replies, and removal leaves nothing registered.
   Name the runtime, your plug program, its environment and the two chats.
   `plugtest.StampManifests` writes your two documents into a plug built with
   `go build`. The reference plug's `TestReferencePlugContract` and Claude's
   `TestClaudePlugContract` are examples.

## Register

`plug.Main` registers your plug with OpenAbstractions on its first start. You
then press Connect on the plug's Panel page, which calls `UpdateConnection`,
and turn on its agent section to enroll it.

## Detached build

`py -3.12 scripts/agent_host_library.py --check --deps` lists each plug
module's packages with `GOWORK=off`. A plug depends on the gateway module, the
published facade module and the modules they require.
