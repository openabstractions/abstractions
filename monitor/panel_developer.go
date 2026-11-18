//go:build paneldev

package main

import (
	"errors"
	"net/http"
	"os"
	"strconv"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// panelDeveloperAvailable reports that this build serves the developer page
// on loopback HTTP (-native=false). Builds made with the paneldev tag have
// it, and Windows builds for the moment.
const panelDeveloperAvailable = true

// A developer Panel reaches only a runtime its caller names. Without
// ABSTRACTION_RUNTIME_ENDPOINT it gets an address nobody serves, so it never
// asks the person's installed runtime for anything and raises no question on
// their screen.
func init() { developerRuntime() }

func developerRuntime() {
	if os.Getenv(bootstrap.RuntimeEndpointVariable) != "" {
		return
	}
	_ = os.Setenv(bootstrap.RuntimeEndpointVariable, listen.Endpoint("paneldev-"+strconv.Itoa(os.Getpid())))
}

// runDeveloperPanel serves the developer page on loopback HTTP until the
// listener closes.
func runDeveloperPanel(run *panelRun, address string, open, quiet bool, request applicationStart, transfer *setup.PublicTransfer) error {
	_, server, listener, panelURL, err := run.bindPage(address, transfer)
	if err != nil {
		return err
	}
	if err := announcePanelURL(os.Stdout, panelURL, quiet, request); err != nil {
		server.Close()
		return err
	}
	defer server.Close()
	if open {
		launch(panelURL)
	}
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
