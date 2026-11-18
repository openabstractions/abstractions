package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const boxOwnCaption = "A Block takes precedence."

// boxOwnLabel is the Permissions sentence for one configured box
// application, named by its kept title (RULING-2026-11-30-box-own-row-default).
func boxOwnLabel(title string) string {
	return "In its sandbox, " + title + " may keep its own chats."
}

type compiledDefaultsReader interface {
	ListCompiledDefaultsContext(context.Context) (rwire.CompiledDefaultPage, error)
}

// boxOwnPolicyApplications reads the compiled box-own defaults the answering
// engine lists and answers the box applications their resources name, one
// per app (RULING-2026-12-05-batch-2 7(c)). A malformed list answers none.
func boxOwnPolicyApplications(ctx context.Context, operator compiledDefaultsReader) []string {
	defaults, err := operator.ListCompiledDefaultsContext(ctx)
	if err != nil {
		if !selectorUnsupported(err) {
			slog.Info("permissions: compiled defaults are unavailable", "component", "panel")
		}
		return nil
	}
	if defaults.Outcome != rwire.PolicyPageOutcomePage {
		return nil
	}
	var apps []string
	for _, d := range defaults.Defaults {
		if d.Name != "box-own" {
			continue
		}
		name, ok := strings.CutPrefix(d.Resource, applicationResource(""))
		if d.Action != grants.ApplicationMessageRetainAction || !ok || !identity.ValidBoxApp(name) || slices.Contains(apps, name) {
			slog.Info("permissions: the compiled box-own defaults are malformed", "component", "panel")
			return nil
		}
		apps = append(apps, name)
	}
	return apps
}

// boxOwnApplicationTransport binds both application reads to the process
// that answered Rights, retaining the App binding's own trust expectation.
var boxOwnApplicationTransport = func(ctx context.Context, machine *facade.Machine, process identity.Process) (applications.ApplicationsTransport, error) {
	binding, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	transport := panelApplicationsTransport(binding.Transport())
	if transport.Server == nil || transport.Dialer != nil {
		return nil, listen.ErrServerUntrusted
	}
	server := *transport.Server
	if expected := server.Process; expected != nil && (expected.PID != process.PID || !expected.StartTime.Equal(process.StartTime)) {
		return nil, listen.ErrServerUntrusted
	}
	server.Process = &process
	transport.Server = &server
	return transport.WithContext(ctx), nil
}

// configuredBoxOwnPermission projects the answering engine's policy for each
// enabled app configured to start boxed, as the Permissions row's label: one
// sentence per app. Each live decision has its own proof. "" shows no row.
func configuredBoxOwnPermission(ctx context.Context, machine *facade.Machine, operator compiledDefaultsReader, process identity.Process) string {
	var labels []string
	for _, app := range boxOwnPolicyApplications(ctx, operator) {
		if label := configuredBoxOwnApp(ctx, machine, process, app); label != "" {
			labels = append(labels, label)
		}
	}
	return strings.Join(labels, " ")
}

// configuredBoxOwnApp is app's sentence when app is enabled and configured
// to start boxed, and "" otherwise.
func configuredBoxOwnApp(ctx context.Context, machine *facade.Machine, process identity.Process, app string) string {
	transport, err := boxOwnApplicationTransport(ctx, machine, process)
	if err != nil {
		slog.Warn("the registration of {app} is unavailable", "component", "permissions", "app", app)
		return ""
	}
	directory := applications.NewApplicationsClient(transport)
	query := applications.Query{Application: app, Limit: 1}
	page, err := directory.Observe(query)
	if err != nil || page.Outcome != applications.OutcomePage {
		slog.Warn("the registration of {app} is unavailable", "component", "permissions", "app", app)
		return ""
	}
	if page.Cursor == "" || len(page.Registrations) != 1 {
		return ""
	}
	title, enabled := explicitEnabledBoxOwnApp(&page.Registrations[0], app)
	if !enabled {
		return ""
	}
	state, err := applications.NewApplicationsOperatorClient(transport).ReadBox(app)
	if err != nil || state.Outcome != applications.OutcomePage || state.Application != app || !state.Boxed ||
		state.Source != applications.BoxSourcePerson && state.Source != applications.BoxSourceDeclaration {
		return ""
	}
	// An empty page at this exact cursor proves there was only one matching
	// visible record and the Apps owner's snapshot has stayed current.
	query.Cursor = page.Cursor
	after, err := directory.Observe(query)
	if err != nil || ctx.Err() != nil || after.Outcome != applications.OutcomePage || after.Cursor != page.Cursor || len(after.Registrations) != 0 {
		return ""
	}
	return boxOwnLabel(title)
}

// explicitEnabledBoxOwnApp answers app's kept title, or its name when the
// title is empty, and whether row establishes app as enabled.
func explicitEnabledBoxOwnApp(row *registration.Registration, app string) (string, bool) {
	// Observe reports aggregate state. It establishes this facet's state
	// only when app is the program record's sole facet.
	if row.State != registration.StateEnabled || len(row.Spec.Applications) != 1 || len(row.Applications) != 1 ||
		len(row.Spec.Providers)+len(row.Spec.Servers)+len(row.Spec.Remotes) != 0 {
		return "", false
	}
	manifest, reading, found := nativeApplicationFacet(row, app)
	if !found || reading == nil || reading.ManifestDigest == "" {
		return "", false
	}
	if title := shownAppTitle(app, manifest.Title, ""); title != "" {
		return title, true
	}
	return app, true
}
