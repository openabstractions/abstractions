package gateway

import (
	"encoding/json"
	"slices"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	wire "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

func TestModelRouteUsesQuietExactRights(t *testing.T) {
	const (
		permit = rights.DecisionOutcomePermitted
		ask    = rights.DecisionOutcomeNotGranted
		deny   = rights.DecisionOutcomeDenied
	)
	needsFirstUse := wire.AvailabilityCauseRights
	missingCredential := wire.AvailabilityCauseCredential
	configuration := wire.AvailabilityCauseConfiguration
	for _, tc := range []struct {
		name             string
		cause            *wire.AvailabilityCause
		host, credential rights.DecisionOutcome
		changed, allow   bool
	}{
		{name: "allowed", host: permit, credential: permit, allow: true},
		{name: "both askable", cause: &needsFirstUse, host: ask, credential: ask, allow: true},
		{name: "credential askable", cause: &needsFirstUse, host: permit, credential: ask, allow: true},
		{name: "blocked host", cause: &needsFirstUse, host: deny, credential: permit},
		{name: "blocked credential", cause: &missingCredential, host: permit, credential: deny},
		{name: "blocked credential while host could ask", cause: &needsFirstUse, host: ask, credential: deny},
		{name: "unknown right", host: rights.DecisionOutcomeUnknownAction, credential: permit},
		{name: "credential without positive availability", cause: &missingCredential, host: permit, credential: permit},
		{name: "unusable credential while missing permits", cause: &missingCredential, host: ask, credential: ask},
		{name: "native caller projection changed", cause: &needsFirstUse, host: permit, credential: permit},
		{name: "configuration unavailable", cause: &configuration, host: ask, credential: ask},
		{name: "policy changed during observation", host: permit, credential: permit, changed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := wire.HostState{Host: "server", Hosted: true, Credential: "account-one", Up: true, Servable: tc.cause == nil, AvailabilityCause: tc.cause}
			allowed := canListModelRoute(host, func(action, resource string) (rights.Decision, error) {
				switch {
				case action == inference.ActionComplete && resource == inference.ResourceHost(host.Host):
					return rights.Decision{Outcome: tc.host, PolicyRevision: "current"}, nil
				case action == credentials.ActionApply && resource == credentials.ResourceFor(host.Credential):
					revision := "current"
					if tc.changed {
						revision = "new"
					}
					return rights.Decision{Outcome: tc.credential, PolicyRevision: revision}, nil
				default:
					t.Fatalf("unexpected Rights subject %q %q", action, resource)
					return rights.Decision{}, nil
				}
			})
			if allowed != tc.allow {
				t.Fatalf("route eligible = %t, want %t", allowed, tc.allow)
			}
		})
	}
	if callableModelPermission(rights.Decision{Outcome: ask, PolicyRevision: "current"}, "unsupported", "host:server") ||
		callableModelPermission(rights.Decision{Outcome: permit}, inference.ActionComplete, "host:server") {
		t.Fatal("an undefined first use or a decision without a revision was advertised")
	}
}

func TestModelRoutesStayWithinUnambiguousListedAliases(t *testing.T) {
	model := Model{Family: "family", Name: "Existing title", Aliases: []string{"chat", "local", "ambiguous", "unmatched", "mismatch", "down"}, Servable: true}
	models := []Model{model}
	chat := []string{router.ProfileChat}
	// An alias can have two distinct, permitted credentials. A duplicate host
	// identity cannot establish which credential applies to its declaration.
	families := []wire.Family{{Family: "family", Names: []wire.Alias{
		{Name: "chat", Host: "b", Hosted: true, Servable: true, Profiles: chat},
		{Name: "chat", Host: "a", Hosted: true, Servable: true, Profiles: chat},
		{Name: "chat", Host: "a", Hosted: true, Servable: true, Profiles: chat},
		{Name: "local", Host: "local", Servable: true, Profiles: chat},
		{Name: "ambiguous", Host: "duplicate", Hosted: true, Servable: true, Profiles: chat},
		{Name: "unmatched", Host: "unknown", Hosted: true, Servable: true, Profiles: chat},
		{Name: "unlisted", Host: "unlisted", Hosted: true, Servable: true, Profiles: chat},
		{Name: "mismatch", Host: "mismatch", Hosted: false, Servable: true, Profiles: chat},
		{Name: "down", Host: "down", Hosted: true, Profiles: chat},
	}}}
	hosts := []wire.HostState{
		{Host: "a", Hosted: true, Credential: "account-a", Base: "undisclosed", Profiles: chat},
		{Host: "b", Hosted: true, Credential: "account-b", Profiles: chat},
		{Host: "local", Credential: "unused-local-label", Profiles: chat},
		{Host: "duplicate", Hosted: true, Credential: "ambiguous-a", Profiles: chat},
		{Host: "duplicate", Hosted: true, Credential: "ambiguous-b", Profiles: chat},
		{Host: "mismatch", Hosted: true, Credential: "mismatched", Profiles: chat},
		{Host: "unlisted", Hosted: true, Credential: "hidden", Profiles: chat},
		{Host: "down", Hosted: true, Credential: "down", Profiles: chat},
	}
	var lookedUp []string
	addModelRoutes(models, families, hosts, func(host wire.HostState) bool {
		lookedUp = append(lookedUp, host.Host)
		return true
	})
	want := []ModelRoute{{Alias: "chat", Hosting: "hosted", Credential: "account-a"}, {Alias: "chat", Hosting: "hosted", Credential: "account-b"}, {Alias: "local", Hosting: "local"}}
	if !slices.Equal(models[0].Routes, want) || !slices.Equal(lookedUp, []string{"b", "a", "local"}) {
		t.Fatalf("routes %+v, checked %v", models[0].Routes, lookedUp)
	}
	legacy := models[0]
	legacy.Routes = nil
	legacyJSON, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	modelJSON, err := json.Marshal(model)
	if err != nil || string(legacyJSON) != string(modelJSON) {
		t.Fatalf("legacy fields changed from %s to %s: %v", modelJSON, legacyJSON, err)
	}
	routeJSON, err := json.Marshal(models[0].Routes)
	if err != nil || string(routeJSON) != `[{"alias":"chat","hosting":"hosted","credential":"account-a"},{"alias":"chat","hosting":"hosted","credential":"account-b"},{"alias":"local","hosting":"local"}]` {
		t.Fatalf("route JSON %s: %v", routeJSON, err)
	}
}

func TestModelRoutesRequireChatOnTheAliasAndMatchedHost(t *testing.T) {
	chat := []string{router.ProfileChat}
	image := []string{router.ProfileImage}
	speech := []string{router.ProfileSpeech}
	mixed := []string{router.ProfileChat, router.ProfileImage}
	listedAliases := []string{"mixed-model", "image-on-mixed-host", "chat-on-speech-host", "speech-model", "no-alias-profile", "no-host-profile"}
	listedProfiles := []string{router.ProfileChat, router.ProfileImage, router.ProfileSpeech}
	models := []Model{{Family: "family", Aliases: slices.Clone(listedAliases), Profiles: slices.Clone(listedProfiles)}}
	families := []wire.Family{{Family: "family", Names: []wire.Alias{
		{Name: "mixed-model", Host: "mixed", Hosted: true, Servable: true, Profiles: mixed},
		{Name: "image-on-mixed-host", Host: "mixed", Hosted: true, Servable: true, Profiles: image},
		{Name: "mixed-model", Host: "image", Hosted: true, Servable: true, Profiles: image},
		{Name: "chat-on-speech-host", Host: "speech", Hosted: true, Servable: true, Profiles: chat},
		{Name: "speech-model", Host: "speech", Hosted: true, Servable: true, Profiles: speech},
		{Name: "no-alias-profile", Host: "mixed", Hosted: true, Servable: true},
		{Name: "no-host-profile", Host: "survey-only", Hosted: true, Servable: true, Profiles: chat},
	}}}
	hosts := []wire.HostState{
		{Host: "mixed", Hosted: true, Credential: "chat-account", Profiles: mixed},
		{Host: "image", Hosted: true, Credential: "image-account", Profiles: image},
		{Host: "speech", Hosted: true, Credential: "speech-account", Profiles: speech},
		{Host: "survey-only", Hosted: true, Credential: "unproven-account"},
	}
	var lookedUp []string
	addModelRoutes(models, families, hosts, func(host wire.HostState) bool {
		lookedUp = append(lookedUp, host.Host)
		return true
	})
	want := []ModelRoute{{Alias: "mixed-model", Hosting: "hosted", Credential: "chat-account"}}
	if !slices.Equal(models[0].Routes, want) || !slices.Equal(lookedUp, []string{"mixed"}) {
		t.Fatalf("routes %+v, checked %v", models[0].Routes, lookedUp)
	}
	if !slices.Equal(models[0].Aliases, listedAliases) || !slices.Equal(models[0].Profiles, listedProfiles) {
		t.Fatalf("legacy aliases %v or profiles %v changed", models[0].Aliases, models[0].Profiles)
	}
}
