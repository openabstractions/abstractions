package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// An application names its own cause with a reason app:<word> and one
// sentence beside it, detail (architect rulings 2026-11-26, application
// causes, and 2026-11-27; FAC-M11). The gateway lists the extension detail
// in its initialize, so the application's core sends the sentence in the
// tools/call answer's _meta. The gateway passes it on, in CallWithDetail's
// detail, only beside such a reason, within its bounds, and holding no value
// the caller sent in a declared secret field (FAC-M5). It drops any other
// detail and writes one log line naming why, never the sentence. The agent
// reads it as untrusted application text (FAC-M25).

// applicationV3ExtensionsMeta is the gateway's initialize _meta member that
// lists the binding extensions it reads (FAC-M1).
func applicationV3ExtensionsMeta() map[string]any {
	return map[string]any{"extensions": []string{"detail"}}
}

// applicationV3CauseReason reports whether reason is an application's own
// cause: app:<word>, word 1..64 bytes of a-z 0-9 _ starting with a letter.
func applicationV3CauseReason(reason string) bool {
	word, ok := strings.CutPrefix(reason, "app:")
	if !ok || word == "" || len(word) > 64 || word[0] < 'a' || word[0] > 'z' {
		return false
	}
	for _, c := range []byte(word) {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// applicationV3DetailBounds reports whether detail is at most 256 bytes of
// UTF-8 with no control characters.
func applicationV3DetailBounds(detail string) bool {
	if len(detail) > 256 || !utf8.ValidString(detail) {
		return false
	}
	return !strings.ContainsFunc(detail, unicode.IsControl)
}

// applicationV3SecretValues lists the strings the caller sent, at any depth,
// under a member named as a secret field of a declared kind or beside a
// member whose value names one.
func applicationV3SecretValues(description *appmodel.Description, arguments string) []string {
	secret := map[string]bool{}
	if description != nil {
		for _, kind := range description.Kinds {
			for _, field := range kind.Fields {
				if field.Role == appmodel.FieldRoleSecret {
					secret[field.Name] = true
				}
			}
		}
	}
	var value any
	if len(secret) == 0 || json.Unmarshal([]byte(arguments), &value) != nil {
		return nil
	}
	var values []string
	var walk func(any, bool)
	walk = func(v any, held bool) {
		switch v := v.(type) {
		case string:
			if held && v != "" {
				values = append(values, v)
			}
		case []any:
			for _, child := range v {
				walk(child, held)
			}
		case map[string]any:
			// A member whose value names a secret field, as in
			// {"widget":"api_key","value":"..."}, makes its siblings held.
			name := ""
			for key, child := range v {
				if s, ok := child.(string); ok && secret[s] {
					name = key
				}
			}
			for key, child := range v {
				walk(child, held || secret[key] || (name != "" && key != name))
			}
		}
	}
	walk(value, false)
	return values
}

// applicationV3AnswerReason is the reason of the one answer record env
// carries.
func applicationV3AnswerReason(env *appmodel.Envelope) string {
	switch {
	case env == nil:
	case env.Result != nil:
		return env.Result.Reason
	case env.Snapshot != nil:
		return env.Snapshot.Reason
	case env.Changes != nil:
		return env.Changes.Reason
	case env.Contexts != nil:
		return env.Contexts.Reason
	case env.Description != nil:
		return env.Description.Reason
	}
	return ""
}

// screenDetail returns the application's detail when it is its own cause's
// sentence: beside an app: reason, within its bounds and holding no value
// the caller sent in a secret field. It drops any other detail and writes
// one log line naming why.
func (g *applicationV3Gateway) screenDetail(application, tool string, description *appmodel.Description, arguments, reason, detail string) string {
	if detail == "" {
		return ""
	}
	why := ""
	switch {
	case !applicationV3CauseReason(reason):
		why = "its reason carries no app: cause"
	case !applicationV3DetailBounds(detail):
		why = "it is longer than 256 bytes, no UTF-8 or holds a control character"
	default:
		for _, value := range applicationV3SecretValues(description, arguments) {
			if strings.Contains(detail, value) {
				why = "it holds a value of a secret field"
				break
			}
		}
	}
	if why == "" {
		return detail
	}
	if g.report != nil {
		g.report(fmt.Errorf("applications@3: %q answered %s with a detail the gateway dropped: %s", application, tool, why))
	}
	return ""
}
