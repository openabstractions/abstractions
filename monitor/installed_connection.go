package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type installedAgentConnection struct {
	party setup.AgentParty
	title string
}

// installedConnection is the connection the Panel's installed-connection page
// shows: the first catalogue entry whose host registers itself. A catalogue
// without one gives the zero connection and a log line.
func installedConnection() installedAgentConnection {
	for _, e := range integrations.All() {
		if e.SelfRegisters {
			if connection, ok := installedConnectionNamed(e.Name); ok {
				return connection
			}
		}
	}
	slog.Info("panel: the integration catalogue names no self-registering host", "component", "panel")
	return installedAgentConnection{}
}

// installedConnectionNamed is the connection of the catalogue entry name, which
// must have a helper on this platform.
func installedConnectionNamed(name string) (installedAgentConnection, bool) {
	e, ok := integrations.Named(name)
	if !ok || integrations.HelperOf(name) == "" {
		return installedAgentConnection{}, false
	}
	return installedAgentConnection{party: setup.AgentParty(e.Name), title: e.Title}, true
}

type installedAgentConnectionView struct {
	Supported        bool     `json:"supported"`
	Outcome          string   `json:"outcome"`
	Revision         string   `json:"revision"`
	Registration     string   `json:"registration"`
	Owned            bool     `json:"owned"`
	HelperState      string   `json:"helper_state"`
	RestartHosts     []string `json:"restart_hosts,omitempty"`
	Failure          string   `json:"update_failure,omitempty"`
	Available        bool     `json:"available"`
	HostRegistration string   `json:"host_registration"`
	HelperEnrollment string   `json:"helper_enrollment"`
	HostProgram      string   `json:"host_program"`
	HelperProgram    string   `json:"helper_program"`
	Reason           string   `json:"reason,omitempty"`
	// Guidance is the page's plain sentence for a failure; Reason is the
	// error for Technical details.
	Guidance string `json:"guidance,omitempty"`
	// IntegrationUpdate is whether an installed integration needs the
	// catalog update to work with this core.
	IntegrationUpdate bool `json:"integration_update,omitempty"`
	// Reconnect is set when the enrolled helper is an earlier one than the
	// installed; ReconnectReason is the closed token of why.
	Reconnect       bool   `json:"reconnect,omitempty"`
	ReconnectReason string `json:"reconnect_reason,omitempty"`
	hostDigest      string
}

// This private composition grants no stock-host enrollment, answering or peer
// rights. Register owns stock metadata; Applications owns the helper's Keep.
type installedAgentConnectionOwner struct {
	connection installedAgentConnection
	descriptor fwire.ApplicationDescriptor
	host       agentImage
	helper     installerIntegrationImage
	native     agentEnrollmentClient
	readHost   func(context.Context) (*fwire.ApplicationDescriptor, error)
	register   func(context.Context, fwire.ApplicationDescriptor) (fwire.ApplicationChange, error)
	admit      func(context.Context, agentImage) (agentImage, error)
	currency   func(context.Context) agentHelperReading

	// hostDeclared is whether the runtime's kept declaration of this
	// integration names the held host, at its path and with the signer its
	// file carries. The runtime keeps that declaration only from an image
	// OpenAbstractions' release proof covers, so the host needs no entry of
	// its own.
	hostDeclared bool
}

func (o *installedAgentConnectionOwner) close() error {
	var helper error
	if o.helper != nil {
		helper = o.helper.Close()
	}
	return errors.Join(helper, o.host.Close())
}

func (o *installedAgentConnectionOwner) read(ctx context.Context) (installedAgentConnectionView, error) {
	v := installedAgentConnectionView{Supported: true, Outcome: "page", Available: true,
		Registration: "absent", HostRegistration: "absent", HelperEnrollment: "none",
		HelperState: "absent", HostProgram: o.host.Program()}
	if err := o.host.Check(ctx); err != nil {
		return v, err
	}
	registered, err := o.readHost(ctx)
	if err != nil {
		return v, err
	}
	hostDigest := applicationDigest(registered)
	v.hostDigest = hostDigest
	if registered != nil {
		switch {
		case hostDigest == applicationDigest(&o.descriptor):
			v.HostRegistration = "registered"
		case appservice.SameApplicationIdentity(*registered, o.descriptor, identity.SameSubjectProgram):
			// The same app's entry with other words: connect registers the
			// installed manifest's words over it.
			v.HostRegistration = "words"
		default:
			v.HostRegistration = "conflict"
		}
	}
	// The declared host connects without an entry of its own. An entry an
	// earlier package wrote for the same program stays as it is; an entry
	// another program holds stays a conflict.
	if o.hostDeclared && v.HostRegistration != "conflict" {
		v.HostRegistration = "registered"
	}
	name := integrations.HelperOf(string(o.connection.party))
	if o.helper != nil {
		if err := o.helper.Check(ctx); err != nil {
			return v, err
		}
		v.HelperProgram, v.HelperState = o.helper.Program(), "current"
		name = agentImageApplication(o.helper, name)
	}
	result, err := o.native.ReadAgentEnrollment(ctx, name)
	if err != nil {
		return v, err
	}
	enrollmentRevision := ""
	switch result.Outcome {
	case applications.OutcomeUnknown:
	case applications.OutcomePage:
		if result.Enrollment == nil {
			return v, fmt.Errorf("%s helper enrollment is unavailable", o.connection.title)
		}
		entry := result.Enrollment
		enrollmentRevision = entry.Revision
		v.HelperEnrollment = entry.State.String()
		if entry.State == applications.AgentEnrollmentStateEnrolled {
			if o.helper == nil {
				return v, fmt.Errorf("%s helper image is unavailable", o.connection.title)
			}
			if !agentEnrollmentMatchesImage(ctx, entry.Program, o.helper) {
				// The enrollment of an earlier helper is not this one's.
				v.HelperEnrollment = "none"
				v.Reconnect, v.ReconnectReason = true, reconnectOlderConnector
			} else if o.currency != nil {
				reading := o.currency(ctx)
				v.HelperState, v.RestartHosts, v.Failure = reading.State, reading.Restart, reading.Failure
			}
		}
	default:
		return v, fmt.Errorf("%s helper enrollment could not be read: %s %s", o.connection.title, result.Outcome, result.Reason)
	}
	// Physical helper creation supplies no saved authority and changes no view
	// revision until its native registration/enrollment changes.
	currency := ""
	if v.HelperEnrollment == "enrolled" {
		currency = v.HelperState
	}
	raw, _ := json.Marshal([]string{o.host.FileKey(), hostDigest, enrollmentRevision, v.HelperEnrollment, currency})
	sum := sha256.Sum256(raw)
	v.Revision = hex.EncodeToString(sum[:])
	if v.HostRegistration == "registered" && v.HelperEnrollment == "enrolled" && v.HelperState == "current" {
		v.Registration, v.Owned = "saved", true
	}
	return v, nil
}

func (o *installedAgentConnectionOwner) connect(ctx context.Context, expected string, registerHost func(context.Context, fwire.ApplicationDescriptor, string) error) (installedAgentConnectionView, error) {
	v, err := o.read(ctx)
	if err != nil {
		return v, err
	}
	if expected != "" && expected != v.Revision {
		v.Outcome = "conflict"
		return v, fmt.Errorf("%s connection changed; check it again", o.connection.title)
	}
	if v.Registration == "saved" {
		return v, nil
	}
	if v.HostRegistration == "conflict" && expected == "" {
		v.Outcome = "conflict"
		return v, fmt.Errorf("%s registration differs; the existing entry was preserved", o.connection.title)
	}
	if o.helper == nil {
		return v, fmt.Errorf("%s helper image is unavailable", o.connection.title)
	}
	state, err := registerPreparedAgentIntegration(ctx, o.connection, "", o.helper, o.native, o.register, o.admit, true)
	if err != nil {
		return v, err
	}
	if state != "enrolled" {
		v.Outcome, v.HelperEnrollment = "connect_pending", state
		return v, nil
	}
	if err := o.host.Check(ctx); err != nil {
		return v, err
	}
	// Keep precedes stock registration. The caller supplies the registration
	// appropriate to first use or the person's review of the shown entry.
	if v.HostRegistration != "registered" {
		if err := registerHost(ctx, o.descriptor, v.hostDigest); err != nil {
			var unknown applicationUnknown
			if errors.As(err, &unknown) {
				v.Outcome = "unknown"
			}
			return v, err
		}
	}
	return o.read(ctx)
}

func (o *installedAgentConnectionOwner) connectFirstUse(ctx context.Context, panel *servicePanel) (installedAgentConnectionView, error) {
	return o.connect(ctx, "", func(ctx context.Context, descriptor fwire.ApplicationDescriptor, shown string) error {
		apps, err := panel.setupApplicationsForPanel(ctx)
		if err != nil {
			return err
		}
		current, readable := registeredApplication(ctx, apps, descriptor.Name)
		if !readable {
			return applicationUnknown("the registered entry could not be read; check Apps")
		}
		if applicationDigest(current) != shown {
			return applicationChanged
		}
		_, err = panel.connectApplication(ctx, descriptor)
		if err == nil {
			return nil
		}
		var refused applicationConflict
		if errors.As(err, &refused) || errors.Is(err, errNativeOwned) {
			return err
		}
		// A failed Register reply can leave the exact entry applied. Read it
		// once through the same directory without issuing another change.
		// A saved read Block can hide a committed entry.
		current, readable = registeredApplication(ctx, apps, descriptor.Name)
		if !readable || current == nil {
			return applicationUnknown("the registration outcome is unknown; check Apps: " + err.Error())
		}
		if applicationDigest(current) == applicationDigest(&descriptor) {
			return nil
		}
		return applicationConflict("the entry changed by another program; review Apps")
	})
}

// installedHostRefusal is why the installed package's manifest descriptor
// names no host the runtime's kept declaration official declares for app,
// placed under the account's local application data folder local, or "".
func installedHostRefusal(descriptor fwire.ApplicationDescriptor, app string, official setup.OfficialProgram, found bool, local string) string {
	switch {
	case !found:
		return "names a host the runtime holds no declaration for yet"
	case descriptor.Name != app || descriptor.Activation != nil:
		return "is not the package's own manifest"
	case descriptor.Program != filepath.Join(local, filepath.FromSlash(official.LocalAppData)):
		return "names another program than its declared host"
	}
	return ""
}

// declaredHostSigned reports whether program, the host the installed
// package's manifest names, carries the signer the runtime's kept
// declaration official declares.
func declaredHostSigned(official setup.OfficialProgram, found bool, program string) bool {
	if !found || official.Signer == "" {
		return false
	}
	signer, signed := officialSigner(program)
	return signed && signer == official.Signer
}

func installedAgentConnectionOwnerFor(ctx context.Context, connection installedAgentConnection, prepare bool, p *servicePanel) (*installedAgentConnectionOwner, error) {
	descriptor, host, declared, err := holdInstalledConnectionHost(ctx, connection)
	if err != nil {
		return nil, err
	}
	o := &installedAgentConnectionOwner{connection: connection, descriptor: descriptor, host: host, hostDeclared: declared}
	var image installerIntegrationImage
	if prepare {
		image, err = prepareInstalledAgentInstallerImage(ctx, connection.party)
	} else {
		image, err = reviewInstalledAgentImage(ctx, connection.party)
	}
	missing := errors.Is(err, os.ErrNotExist) || errors.Is(err, setup.ErrNoInstalledAgentImage)
	if err != nil && !(missing && !prepare) {
		return nil, errors.Join(err, o.close())
	}
	if image != nil {
		o.helper = image
	}
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, errors.Join(err, o.close())
	}
	o.native = contextEnrollmentClient{
		read: func(ctx context.Context, name string) (applications.AgentEnrollmentResult, error) {
			return applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).ReadAgentEnrollment(name)
		}, set: applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).SetAgentEnrollment}
	o.readHost = func(ctx context.Context) (*fwire.ApplicationDescriptor, error) {
		apps, err := p.setupApplicationsForPanel(ctx)
		if err != nil {
			return nil, err
		}
		entry, readable := registeredApplication(ctx, apps, o.descriptor.Name)
		if !readable {
			return nil, fmt.Errorf("%s registration could not be read", o.connection.title)
		}
		return entry, nil
	}
	o.register = func(ctx context.Context, d fwire.ApplicationDescriptor) (fwire.ApplicationChange, error) {
		directory, err := panelMachine().ResolveApplicationsV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return fwire.ApplicationChange{}, err
		}
		return directory.WithContext(ctx).Register(d)
	}
	o.admit = func(ctx context.Context, image agentImage) (agentImage, error) {
		return admitAgentImageForConnection(ctx, image, connection.party)
	}
	o.currency = func(ctx context.Context) agentHelperReading {
		if o.helper == nil {
			return agentHelperReading{State: "absent"}
		}
		return panelAgentHelperReading(ctx, connection.party, o.helper.Program(), o.helper.FileKey())
	}
	return o, nil
}
