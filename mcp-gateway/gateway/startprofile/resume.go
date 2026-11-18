package startprofile

import (
	"encoding/hex"
	"errors"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Resume is selected by Messages from its current retained chat binding.
// It travels only on the existing admitted owned-start channel, grants no
// authority, and is never accepted as an ordinary tool argument. Host is the
// integration's own selection detail; only the integration parses it.
type Resume struct{ Context, Binding, Host, Revision string }

// ResumeMetaKey names the Resume in an owned start's metadata.
const ResumeMetaKey = "oa_receiver_cold"

// Claim checks the host-neutral fields and decodes the retained binding.
func (r *Resume) Claim() (*msg.ChatBinding, error) {
	bad := func() (*msg.ChatBinding, error) {
		return nil, errors.New("owned cold resume correlation unavailable")
	}
	if r == nil || !label.MatchString(r.Context) || len(r.Host) > 4096 || len(r.Binding) > 8192 {
		return bad()
	}
	digest, err := hex.DecodeString(r.Revision)
	if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != r.Revision {
		return bad()
	}
	claim, err := msg.DecodeChatBinding([]byte(r.Binding))
	if err != nil || claim.SourceInstance != "" || claim.ChatTitle != "" {
		return bad()
	}
	return claim, nil
}

// Metadata is the Resume's owned-start metadata value. The Host field keeps
// its first wire name, cwd_key, so runtimes and helpers of either age agree.
func (r *Resume) Metadata() map[string]any {
	return map[string]any{"context": r.Context, "binding": r.Binding, "cwd_key": r.Host, "revision": r.Revision}
}

// ParseResume returns the Resume an owned start carries, or nil when none
// was sent. valid is the integration's own check of the selection.
func ParseResume(meta map[string]any, valid func(*Resume) error) (*Resume, error) {
	raw, present := meta[ResumeMetaKey]
	if !present {
		return nil, nil
	}
	fields, ok := raw.(map[string]any)
	if !ok || len(fields) != 4 {
		return nil, errors.New("owned cold resume metadata invalid")
	}
	r := new(Resume)
	for name, out := range map[string]*string{"context": &r.Context, "binding": &r.Binding, "cwd_key": &r.Host, "revision": &r.Revision} {
		v, ok := fields[name].(string)
		if !ok {
			return nil, errors.New("owned cold resume metadata invalid")
		}
		*out = v
	}
	if _, err := r.Claim(); err != nil {
		return nil, err
	}
	if valid != nil {
		if err := valid(r); err != nil {
			return nil, err
		}
	}
	return r, nil
}
