package main

import (
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// allowlistServeFlags are the model host serve flags the runtime derives from
// its own inventory: the hosted-model allowlist, each model's content digest
// and the store configurations that read those models.
var allowlistServeFlags = map[string]bool{argModel: true, argModelContent: true, argConfig: true}

// splitServeAllowlist reads a model host serve line through walkServeLine
// with every flag the runtime writes (serveFlags), so a value such as an
// --engine-arg that itself looks like a flag stays that flag's value. It
// returns the line without its allowlist entries, the entries as flag and
// value pairs in order, and the index in rest where they belong: where the
// first entry stood, so a line hostArguments wrote keeps its order (the
// video flags follow the models), or after the flags when the line has none.
func splitServeAllowlist(args []string) (rest, entries []string, at int) {
	var known []string
	first := -1
	tail := walkServeLine(args, serveFlags, argEmbed, func(name, value string, inline bool) {
		switch {
		case allowlistServeFlags[name]:
			if first < 0 {
				first = len(known)
			}
			entries = append(entries, name, value)
		case name == argEmbed && inline:
			known = append(known, name+"="+value)
		case name == argEmbed:
			known = append(known, name)
		default:
			known = append(known, name, value)
		}
	})
	if len(args) > 0 && args[0] == "serve" {
		rest = append(rest, "serve")
	}
	at = len(rest) + len(known)
	if first >= 0 {
		at = len(rest) + first
	}
	rest = append(rest, known...)
	return append(rest, tail...), entries, at
}

// allowlistValues is the values entries gives flag.
func allowlistValues(entries []string, flag string) []string {
	var out []string
	for i := 0; i+1 < len(entries); i += 2 {
		if entries[i] == flag {
			out = append(out, entries[i+1])
		}
	}
	return out
}

// cloneProviderFacet is a deep copy through the generated codec.
func cloneProviderFacet(f registration.ProviderFacet) registration.ProviderFacet {
	if raw, err := registrationEncoded(registration.EncodeProviderFacet, &f); err == nil {
		if v, err := registration.DecodeProviderFacet(raw); err == nil {
			return *v
		}
	}
	return f
}
