package gateway

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// AgentNames is the host's table of the agent apps a person names when asking
// to message one. A backend that implements it lends the messages tools the
// titles for their text. The receiving service resolves every receiver word;
// enrollment, authorization and live inbox lookup remain its authority.
type AgentNames interface {
	// AgentTitles lists the agent apps' titles in the order the messages
	// guidance names them.
	AgentTitles() []string
	// AgentTitle names an agent app as the person knows it, and reports
	// whether the table knows the app.
	AgentTitle(app string) (string, bool)
}

// noAgentNames is the table of a host that names no agent apps.
type noAgentNames struct{}

func (noAgentNames) AgentTitles() []string            { return nil }
func (noAgentNames) AgentTitle(string) (string, bool) { return "", false }

// agentNamesOf is the backend's table, or a table with no names.
func agentNamesOf(b any) AgentNames {
	if live, ok := b.(liveAgentNamesSource); ok {
		return live.CurrentAgentNames()
	}
	if names, ok := b.(AgentNames); ok {
		return names
	}
	return noAgentNames{}
}

// receiverFieldMax is the length of PrepareRequest.receiver in bytes.
const receiverFieldMax = 68

// ReceiverName is the word a person or model wrote, unchanged: the receiving
// service resolves it. The table is kept for the callers' signatures.
func ReceiverName(_ AgentNames, label string) string {
	return strings.TrimSpace(label)
}

// ReceiverResource is the receiver a word is sent as: app:<word>, the only
// form the receiving service reads.
func ReceiverResource(names AgentNames, label string) string {
	name := ReceiverName(names, label)
	if strings.HasPrefix(name, "app:") {
		return name
	}
	return "app:" + name
}

// receiverResolver is a backend that asks the receiving service which app a
// receiver word reaches. ResolveReceiver answers the app's name without the
// app: prefix, or "" when the service named none.
type receiverResolver interface {
	ResolveReceiver(ctx context.Context, word string) string
}

// ResolvedReceiver is the name of the app a receiver word reaches, without
// the app: prefix. An app:<name> word names that app. Any other word is
// resolved once by the receiving service through the backend; when the
// service names no app, the catalogue's receiver labels translate it, and
// any other word stays as written.
func ResolvedReceiver(ctx context.Context, b any, word string) string {
	word = strings.TrimSpace(word)
	if strings.HasPrefix(word, "app:") {
		return strings.TrimPrefix(word, "app:")
	}
	if word == "" {
		return ""
	}
	if r, ok := b.(receiverResolver); ok {
		if name := r.ResolveReceiver(ctx, word); name != "" {
			return name
		}
	}
	return integrations.ReceiverOf(word)
}

// ReceiverTooLong reports a word whose app:<word> form does not fit the
// receiver field.
func ReceiverTooLong(label string) bool {
	return len("app:"+strings.TrimPrefix(strings.TrimSpace(label), "app:")) > receiverFieldMax
}

// titleOfWord is the table's title that a word equals, ignoring case and
// surrounding spaces.
func titleOfWord(names AgentNames, word string) (string, bool) {
	word = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(word), "app:"))
	for _, title := range names.AgentTitles() {
		if strings.EqualFold(title, word) {
			return title, true
		}
	}
	return "", false
}

// AgentTitle names an app as the person knows it: the table's title for an
// agent app, otherwise its name without the app: prefix.
func AgentTitle(names AgentNames, app string) string {
	app = strings.TrimPrefix(app, "app:")
	if title, ok := names.AgentTitle(app); ok {
		return title
	}
	if title, ok := titleOfWord(names, app); ok {
		return title
	}
	return app
}

// AgentTitleText is how an app stands in model-facing text. The signed
// catalogue's title for one of its helpers stands as written. Any other
// title or name, such as a title an app registered for itself, stands as a
// JSON string literal of at most 64 characters. A name that is empty or
// holds a control, line-break or direction character is "", and the caller
// writes its generic words instead.
func AgentTitleText(names AgentNames, app string) string {
	app = strings.TrimPrefix(strings.TrimSpace(app), "app:")
	title := AgentTitle(names, app)
	if catalogue, ok := (integrations.Names{}).AgentTitle(app); ok && catalogue == title {
		return title
	}
	return QuotedLabel(title)
}

// QuotedLabel is a name as a JSON string literal of at most 64 characters, or
// "" for a name that is empty or holds a control, line-break or direction
// character.
func QuotedLabel(name string) string {
	name, ok := liveAgentTitle(name)
	if !ok {
		return ""
	}
	raw, err := json.Marshal(name)
	if err != nil {
		return ""
	}
	return string(raw)
}

// agentTitleList joins the table's titles as prose: "A", "A or B", "A, B or C".
func agentTitleList(names AgentNames) string {
	titles := names.AgentTitles()
	switch len(titles) {
	case 0:
		return ""
	case 1:
		return titles[0]
	}
	return strings.Join(titles[:len(titles)-1], ", ") + " or " + titles[len(titles)-1]
}
