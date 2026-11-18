package agentconn

import (
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// plugStart is how this process started: its program path, arguments and
// environment, read when the package initializes and so before any Host
// method runs. A plug's successor starts the same way. A key the agent app
// hands its plug in the environment reaches the successor only.
var plugStart = func() (start struct {
	program       string
	args, environ []string
}) {
	start.program, _ = os.Executable()
	start.args = append([]string(nil), os.Args[1:]...)
	start.environ = os.Environ()
	return start
}()

// HostChatRuntimeOwned is a HostChat whose connection the runtime started
// for one chat. That connection stays with the exact process the runtime
// started, so it hands nothing over.
type HostChatRuntimeOwned interface {
	RuntimeOwned() bool
}

// hostedApplication is the application this process serves as a plug, or "".
func hostedApplication() string {
	if h := hosted.Load(); h != nil {
		return h.application
	}
	return ""
}

// plugBindingTools are the calls that bind a plug's chat, each with the
// call that ends it: oa_chat_start, and every former name the plug serves
// for it. A former start pairs with the former end when formerEnd reports
// that the Host serves one, and with oa_chat_end otherwise.
func plugBindingTools(application string, formerEnd bool) map[string]string {
	tools := map[string]string{ToolChatStart: ToolChatEnd}
	name, ok := plugFormerName(application)
	if !ok {
		return tools
	}
	ends := gateway.MessagesPlugFormerToolNames(name, ToolChatEnd)
	for i, former := range gateway.MessagesPlugFormerToolNames(name, ToolChatStart) {
		end := ToolChatEnd
		if formerEnd && i < len(ends) {
			end = ends[i]
		}
		if _, taken := tools[former]; !taken && former != ToolChatEnd {
			tools[former] = end
		}
	}
	return tools
}

// hostedBindingTools are plugBindingTools of the application this process
// serves as a plug.
func hostedBindingTools() map[string]string {
	h := hosted.Load()
	if h == nil {
		return plugBindingTools("", false)
	}
	return plugBindingTools(h.application, h.formerEnd)
}

// plugPrivateStart reports a plug's chat start carrying a headers watch:
// the opt-in belongs to this process and is never replayed.
func plugPrivateStart(_ string, arguments json.RawMessage) bool {
	return includesHeadersWatch(arguments)
}

// firstPresence is the outcome of a plug's first presence attempt for its
// own application and connection context.
type firstPresence struct {
	once sync.Once
	done chan struct{}
	err  error
}

func newFirstPresence() *firstPresence { return &firstPresence{done: make(chan struct{})} }

// settle records the first outcome: nil when the runtime admitted the
// process, else the cause of the refusal.
func (p *firstPresence) settle(err error) {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.err = err
		close(p.done)
	})
}

// presenceAttempt runs attempt and settles the first outcome as admitted
// when the runtime admits it. A refusal settles it once the presence
// supervisor confirms it: parked, or final.
func (s *agentStdio) presenceAttempt(attempt func(ready func(string)) error) func(func(string)) error {
	return func(ready func(string)) error {
		return attempt(func(contextName string) {
			s.firstPresence.settle(nil)
			ready(contextName)
		})
	}
}

// answerReplayedInitialize holds each request a predecessor replays under
// its replay id until this process's first presence attempt has an outcome.
// Admitted, the line goes on to the local server. Refused, the predecessor
// gets an error with the runtime's reason, and the switch does not commit.
// The host's own requests pass at once.
func (s *agentStdio) answerReplayedInitialize(message handover.RPC) bool {
	if s.firstPresence == nil || message.Method == "" {
		return true
	}
	var id string
	if json.Unmarshal(message.ID, &id) != nil || !strings.HasPrefix(id, handover.ReplayIDPrefix) {
		return true
	}
	select {
	case <-s.firstPresence.done:
	case <-s.Relay.Done():
		return false
	}
	if s.firstPresence.err == nil {
		return true
	}
	refusal, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": message.ID, "error": map[string]any{"code": -32001, "message": "OpenAbstractions did not admit this program: " + s.firstPresence.err.Error()}})
	s.LockOutput()
	//unchecked: a predecessor that stopped reading ends this process through its closed stdin
	_, _ = s.HostOut().Write(append(refusal, '\n'))
	s.UnlockOutput()
	return false
}
