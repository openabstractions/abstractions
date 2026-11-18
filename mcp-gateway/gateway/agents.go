package gateway

import "strings"

// AgentNames is the host's table of the agent apps a person names when asking
// to message one. A backend that implements it lends the messages tools those
// names; without it the tools take receivers as app:<name>. The table
// translates display labels only: enrollment, authorization and live inbox
// lookup remain the receiving service's authority.
type AgentNames interface {
	// AgentTitles lists the agent apps' titles in the order the messages
	// guidance names them.
	AgentTitles() []string
	// AgentReceiver translates a label a person or model writes into the
	// receiving app's name, and returns any other label unchanged.
	AgentReceiver(label string) string
	// AgentTitle names an agent app as the person knows it, and reports
	// whether the table knows the app.
	AgentTitle(app string) (string, bool)
}

// noAgentNames is the table of a host that names no agent apps.
type noAgentNames struct{}

func (noAgentNames) AgentTitles() []string             { return nil }
func (noAgentNames) AgentReceiver(label string) string { return label }
func (noAgentNames) AgentTitle(string) (string, bool)  { return "", false }

// agentNamesOf is the backend's table, or a table with no names.
func agentNamesOf(b any) AgentNames {
	if names, ok := b.(AgentNames); ok {
		return names
	}
	return noAgentNames{}
}

// ReceiverName is the receiving app's name for a label, through the table.
func ReceiverName(names AgentNames, label string) string {
	return names.AgentReceiver(label)
}

// ReceiverResource is the app:<name> resource a label names.
func ReceiverResource(names AgentNames, label string) string {
	name := ReceiverName(names, label)
	if strings.HasPrefix(name, "app:") {
		return name
	}
	return "app:" + name
}

// AgentTitle names an app as the person knows it: the table's title for an
// agent app, otherwise its name without the app: prefix.
func AgentTitle(names AgentNames, app string) string {
	app = strings.TrimPrefix(app, "app:")
	if title, ok := names.AgentTitle(app); ok {
		return title
	}
	return app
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

// receiverChoice lists the table's titles before tail, the generic receiver
// form: "A, B, C or tail".
func receiverChoice(names AgentNames, tail string) string {
	titles := names.AgentTitles()
	if len(titles) == 0 {
		return tail
	}
	return strings.Join(titles, ", ") + " or " + tail
}
