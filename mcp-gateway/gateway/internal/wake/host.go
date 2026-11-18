// Package wake starts or resumes a turn in an agent's host program for a
// message. The runtime chooses the chat and its Resume; the plug's Host
// says how its program runs. Package wake treats Resume.Host as opaque: it
// carries the value and never parses it.
package wake

import (
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// Resume, ResumeMetaKey and ParseResume name the runtime's retained-chat
// record for a Host, which reads it from its Request.
type Resume = startprofile.Resume

const ResumeMetaKey = startprofile.ResumeMetaKey

var ParseResume = startprofile.ParseResume

// Request is one wake: the chat's context, the session it targets, the
// message's wake key and the retained selection the runtime chose.
type Request struct {
	Context string
	Target  string
	Wake    string
	Resume  *Resume
}

// Command is how a host program starts or resumes a turn.
type Command struct {
	Program string
	Args    []string
	// Env holds NAME=value entries added to the helper's own environment.
	Env []string
	Dir string
}
