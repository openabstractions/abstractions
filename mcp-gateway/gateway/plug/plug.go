// Package plug lets anyone connect an AI agent program to OpenAbstractions.
// The result is an agent plug: a small program, built from this package and
// one type you write, that makes each chat of your agent a member of
// OpenAbstractions messaging.
//
// With a plug, a chat in your agent gets a mailbox: it can send messages to
// chats of other agents, read and answer the messages it receives, and wait
// for new ones. When a message arrives for a chat that is not reading
// messages, the plug starts a turn in that chat, even when your program is
// closed. Such a woken turn may only read and reply until the person allows
// more. The chat can watch its mailbox, the questions the person allowed it
// to answer, and the answers to its own requests. It also gets
// OpenAbstractions' other tools: models, pictures, applications and jobs.
//
// Your agent program starts the plug as the MCP server of each chat. This
// package does the rest the same way for every agent: the MCP server, the
// mailbox, staying reachable after OpenAbstractions restarts or updates,
// starting turns, keeping woken turns reply-only, answering questions,
// notifying the person when a turn cannot start, and logging. When a new
// release of your program is installed while a chat is open, the running
// plug starts the new program and moves the chat to it. What it cannot
// know about your program you state by implementing Host, and your main
// function calls Main:
//
//	//go:embed application-manifest.json
//	var application []byte
//	//go:embed panel-manifest.json
//	var panel []byte
//
//	func main() { os.Exit(plug.Main(myagent.Host{}, application, panel)) }
//
// Your program's hooks or plugin, if it has them, call the plug's tools
// oa_chat_start and oa_chat_end when a chat opens and closes, and
// oa_messages_person_turn when the person types in a chat.
package plug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	identity "github.com/openabstractions/abstraction-identity"
	"io"
	"iter"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
)

// Host is your agent program as your plug knows it. The plug calls these
// methods; a Host never calls OpenAbstractions itself.
//
// Every method returns before ctx's deadline and may be called from several
// goroutines at once. A method returns ErrNotFound, ErrUnavailable or
// ErrUnsupported as its comment says. The plug logs any other error as a
// defect and treats it as ErrUnavailable.
type Host interface {
	// Program finds the copy of your program that a new turn runs. When it
	// returns a new Path with the same Install, the plug treats it as your
	// program after an update.
	// ErrNotFound: your program is not installed.
	Program(ctx context.Context) (Program, error)

	// Running reports whether your program is open now.
	// ErrUnavailable: it cannot tell; the plug then treats it as open.
	Running(ctx context.Context) (bool, error)

	// TurnCommand returns the command that runs one turn for a message in a
	// chat where nobody is reading messages. The plug runs it as the person
	// signed in to this computer, records it, and reports how it ended.
	//
	// With t.Resume set the chat is closed, and the command continues it, in
	// your running program or in a new one. With t.Resume nil the chat is
	// open in your running program, and the command hands it the turn
	// through your program's own command line or queue.
	// When the command hands the turn to your running program, set
	// `HandsOver`; the turn counts as started only when that program exits
	// with status 0.
	// Build the command in your own code. Use t.Resume.Chat.Launch for the
	// folder the turn runs in, and nothing else in it for the program, its
	// arguments or its permissions.
	// ErrUnsupported: your program can never run that turn, such as a chat
	// with no session or folder. The message waits in the chat's inbox, and
	// the chat reads it with oa_messages_read.
	// A state of your program that changes by itself or by the person is
	// ErrUnavailable, never ErrUnsupported; the program open or running a
	// turn is ErrBusy.
	// ErrNotFound: your program no longer has that chat. OpenAbstractions
	// forgets that chat until it opens its inbox again.
	// ErrUnavailable: your program or its chat cannot be read right now,
	// including a program that went away since Program. The message waits.
	// Before it returns, TurnCommand may prepare your program for the turn. Run that
	// preparation within ctx and make it safe to repeat. The plug removes
	// its own earlier queued wakes through HostQueuedTurns.
	// Read your program's abilities within ctx; keep no time limit of your
	// own.
	TurnCommand(ctx context.Context, t Turn) (Command, error)

	// ChatOf reads which of your program's chats a tool call came from, and
	// the chat's current title. meta is the call's MCP "_meta" object as
	// JSON. A Host may also read the plug process's environment variables,
	// which your program set when it started the plug. OpenAbstractions
	// decides rights from the plug's verified program file, and this result
	// only places the call in a chat.
	// Read only what your program sets for the plug it starts: the call's
	// _meta, or environment variables your program sets for its MCP servers.
	// Set Launch only from those facts: Session is ChatID, and Cwd is the
	// chat's working folder.
	// ErrNotFound: the call names no chat.
	ChatOf(ctx context.Context, meta []byte) (messages.ChatBinding, error)

	// Connection reports whether your plug's pieces inside your program are
	// in place and current: the entry that starts the plug as an MCP server,
	// and any hooks or plugin. OpenAbstractions shows it on your plug's
	// settings page.
	// ErrUnavailable: your program's settings cannot be read now.
	Connection(ctx context.Context) (Connection, error)

	// UpdateConnection puts those pieces in place or repairs them, when the
	// person presses Connect or Repair, or after your plug updates.
	// ErrUnavailable: a settings file is busy; the person may try again.
	UpdateConnection(ctx context.Context) error

	// RemoveConnection takes those pieces out, when the person presses
	// Disconnect or removes your plug.
	// ErrUnavailable: a settings file is busy; the person may try again.
	RemoveConnection(ctx context.Context) error
}

// HostChatAtStart is a Host that knows its plug's chat when the plug starts.
type HostChatAtStart interface {
	// ChatAtStart reads which of your program's chats this plug was started
	// for, before any tool call names it. The same rules as ChatOf apply:
	// read only what your program sets for the plug it starts, and the result
	// only places the plug in a chat. It may wait for your program's own facts
	// until ctx ends.
	// ErrNotFound: your program names no chat yet; the plug binds from calls.
	ChatAtStart(ctx context.Context) (messages.ChatBinding, error)
}

// HostAdapterKeyAtStart is a Host whose program hands its plug, at start,
// the key its host pieces send as adapter_key.
type HostAdapterKeyAtStart interface {
	// AdapterKeyAtStart returns that key, or "" for none. Read it from what
	// your program set for this plug, and take it out of the plug's
	// environment before returning.
	AdapterKeyAtStart() string
}

// HostFormerChatStart is a Host whose installed host pieces of an earlier
// release still call oa_chat_start under the name the plug's former-names
// table gives.
type HostFormerChatStart interface {
	FormerChatStart() FormerChatStart
}

// FormerChatStart translates an earlier start tool to oa_chat_start.
type FormerChatStart struct {
	// Schema is the earlier input schema.
	Schema map[string]any
	// Arguments turns the earlier arguments into oa_chat_start's.
	Arguments func(json.RawMessage) (json.RawMessage, error)
	// Answer turns oa_chat_start's answer into the earlier one.
	Answer func(json.RawMessage) json.RawMessage
}

// HostChatLifecycle is a Host whose program's host pieces call oa_chat_start
// and oa_chat_end when a chat opens and closes, and refuse a model's call to
// them. Without it the plug serves neither tool and no adapter key latches.
type HostChatLifecycle interface{ ChatLifecycle() bool }

// HostResultLimit is a Host whose program limits one tool result.
// ResultLimit is that limit in tokens, read from the program's own setting
// with the program's documented default; 0 states no limit. The plug hands
// a message page larger than the limit out in parts. A Host without it gets
// whole pages.
type HostResultLimit interface{ ResultLimit() int }

// HostFormerChatEnd is a Host whose installed host pieces of an earlier
// release still call oa_chat_end under the name the plug's former-names
// table gives.
type HostFormerChatEnd interface {
	FormerChatEnd() FormerChatEnd
}

// FormerChatEnd translates an earlier end tool to oa_chat_end.
type FormerChatEnd struct {
	// Schema is the earlier input schema.
	Schema map[string]any
	// Arguments turns the earlier arguments into oa_chat_end's.
	Arguments func(json.RawMessage) (json.RawMessage, error)
	// Answer turns oa_chat_end's answer into the earlier one.
	Answer func(json.RawMessage) json.RawMessage
}

// HostQueuedTurns is a Host whose program keeps turns queued for a chat.
type HostQueuedTurns interface {
	// RemoveQueuedTurns goes through the turns your program holds queued
	// for chat, your program's own ID of the chat, and removes each one
	// whose text remove reports true. Keep every other queued turn. Pass
	// remove only the text of a turn that holds one text item. Return how
	// many turns were removed. Run within ctx and make it safe to repeat.
	// ErrUnavailable: the queue cannot be read or changed now.
	RemoveQueuedTurns(ctx context.Context, chat string, remove func(text string) bool) (int, error)
}

// HostChats is a Host that can list its program's chats.
type HostChats interface {
	// Chats yields your program's chats that OpenAbstractions may attach,
	// newest first by updated time and then by chat ID, each Chat set as
	// ChatOf sets one. Stop when yield returns false. Read within ctx; keep
	// no limit of your own.
	// ErrUnavailable: your program's chats cannot be read now.
	Chats(ctx context.Context) iter.Seq2[messages.ListedChat, error]
}

// HostChatsWatch is a Host that learns when its program adds a chat or
// changes a chat's title, working folder or predecessor.
type HostChatsWatch interface {
	// WatchChats runs until ctx ends and calls changed after each such
	// change. It reads only what Chats and Chat read, and never a chat's
	// messages.
	// ErrUnavailable: your program's chats cannot be watched now; the plug
	// calls WatchChats again on the instance's next start.
	WatchChats(ctx context.Context, changed func()) error
}

// HostChatRecord is a Host whose program keeps its own record of its chats
// that the plug can read.
type HostChatRecord interface {
	// Chat reads the chat with your program's ID id as your program records
	// it now.
	// ErrNotFound: your program has no such chat.
	// ErrUnavailable: the record cannot be read now.
	Chat(ctx context.Context, id string) (ChatRecord, error)
}

// ChatRecord is one chat as your program records it.
type ChatRecord struct {
	Title       string // the title your program shows, or empty
	Predecessor string // your program's ID of the chat this one continues, or empty
}

// HostOnlyTools are the plug's tools that only your host piece calls: the
// start and the end of a chat's receiving. A model that could call them
// could end a chat's receiving, so each host piece offers them to no model
// and refuses a model's call to any of them, under any server name.
func HostOnlyTools() []string {
	return []string{agentconn.ToolChatStart, agentconn.ToolChatEnd}
}

// HostStartsOpenTurns is a Host that runs turns for chats open in your
// running program through TurnCommand with a nil Resume.
type HostStartsOpenTurns interface {
	// StartsOpenTurns reports whether the plug asks TurnCommand for a turn
	// in an open chat. Without it, or when it returns false, an open chat
	// reads its messages itself.
	StartsOpenTurns() bool
}

// Program is your agent program as installed on this computer.
type Program struct {
	Path    string // the executable file
	Install string // the installation folder; one Install is one program across updates
	Version string // the version the program states, or empty when unread
}

// Turn is one message that should start a turn in a chat.
type Turn struct {
	// Inbox names the chat's mailbox in OpenAbstractions.
	Inbox string
	// Pointer is the text the turn starts with. It asks the model to call
	// oa_messages_read, or oa_messages_wait in older forms, with its ticket;
	// the read hands over the message and marks the turn as started by
	// another agent.
	Pointer string
	// Resume is the closed chat to continue, or nil for an open chat.
	Resume *Resume
	// HostChat is the plug's own ID of the chat, open or closed.
	HostChat string
}

// Resume is a closed chat that OpenAbstractions chose to continue.
type Resume struct {
	// Chat is the chat as OpenAbstractions keeps it: what ChatOf returned in
	// the chat's own plug, with Launch only while the chat's folder is still
	// the same folder. Launch is data your program reported. Check its
	// folder again before you use it.
	Chat     messages.ChatBinding
	HostChat string // Chat.ChatID, your program's own ID of the chat
}

// Command is a program to run.
type Command struct {
	Program string
	Args    []string
	Env     []string // NAME=value entries added to the plug's environment
	Dir     string   // working folder; empty is the plug's own
	// HandsOver is true when the program passes the turn to your running
	// program and exits. The plug then waits for it to exit, within the time
	// of the call that asked for the turn, and a nonzero exit status means
	// the turn did not start. Leave it false when the program runs the turn
	// itself.
	HandsOver bool
}

// HostTurnResult is a Host that reads how a turn its program runs itself
// ended.
type HostTurnResult interface {
	// TurnSucceeded reads the turn's standard output while the turn runs
	// and answers nil when the program's own result reports success. The
	// plug streams the output to it and keeps no copy of its own. A turn
	// succeeded when it exits with code 0 and, on a Host with
	// TurnSucceeded, TurnSucceeded answered nil. It applies only to a turn
	// the program runs itself. The turn ends when its own process has
	// exited, also while a program it started still holds its output:
	// TurnSucceeded then reads what the program wrote and reaches the end
	// of the output after it, so it answers from the program's complete
	// result.
	TurnSucceeded(ctx context.Context, output io.Reader) error
}

// turnResultOf is host's TurnSucceeded, or nil for a Host without it.
func turnResultOf(host Host) func(context.Context, io.Reader) error {
	if r, ok := host.(HostTurnResult); ok {
		return r.TurnSucceeded
	}
	return nil
}

// Connection is the state of your plug's pieces in your program.
type Connection struct {
	Connected bool
	Detail    string // one plain sentence for the person when Connected is false
}

var (
	ErrNotFound    = errors.New("not found")
	ErrUnavailable = errors.New("unavailable now")
	ErrUnsupported = errors.New("not supported by this agent program")
	// ErrBusy is the ErrUnavailable of TurnCommand for a program that is
	// open or runs a turn: the message waits for it to close.
	ErrBusy = fmt.Errorf("%w: the program is open or runs a turn", ErrUnavailable)
)

// InstanceArgument is the argument your application manifest's start
// recipe passes when OpenAbstractions starts the plug itself.
const InstanceArgument = "--oa-instance"

// ConnectionRemoveArgument is the command line an integration's uninstaller
// starts the helper with: the helper takes its entry out of the app's
// settings through Host.RemoveConnection and exits, with no runtime.
const ConnectionRemoveArgument = "--oa-connection-remove"

// SameProgram reports whether a settings entry's command names the plug's
// program file: by file identity when both exist, by name when one is gone.
func SameProgram(command, plugFile string) bool {
	return identity.SameSubjectProgram(command, plugFile)
}
