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
// notifying the person when a turn cannot start, and logging. What it cannot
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
	"errors"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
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
	// ErrUnsupported: your program has no way to run that turn. The message
	// waits in the chat's inbox, and the chat reads it with oa_messages_read.
	// ErrNotFound: your program no longer has that chat. OpenAbstractions
	// forgets that chat until it opens its inbox again.
	// ErrUnavailable: your program or its chat cannot be read right now,
	// including a program that went away since Program. The message waits.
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

// Connection is the state of your plug's pieces in your program.
type Connection struct {
	Connected bool
	Detail    string // one plain sentence for the person when Connected is false
}

var (
	ErrNotFound    = errors.New("not found")
	ErrUnavailable = errors.New("unavailable now")
	ErrUnsupported = errors.New("not supported by this agent program")
)

// InstanceArgument is the argument your application manifest's start
// recipe passes when OpenAbstractions starts the plug itself.
const InstanceArgument = "--oa-instance"
