package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	core "github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
)

type readinessRow struct {
	Name       string `json:"name"`
	Label      string `json:"label"`
	Capability string `json:"capability"`
	Contract   string `json:"contract"`
	Status     string `json:"status"`
	Provider   string `json:"provider,omitempty"`
}

type readinessView struct {
	BootstrapLabel string `json:"bootstrapLabel"`
	Bootstrap      string `json:"bootstrap"`
	Detail         string `json:"detail,omitempty"`
	// Explicit is set when this Panel was started against a named runtime
	// (-runtime-endpoint/-runtime-program) rather than an installed one: the
	// bootstrap fields above describe installed-runtime detection, which does
	// not apply and must not contradict this.
	Explicit     *explicitRuntime `json:"explicit,omitempty"`
	Capabilities []readinessRow   `json:"capabilities"`
	Error        string           `json:"error,omitempty"`
	// Start is the sentence for the Panel's last failed start of the
	// installed runtime, when that failure has one.
	Start     string `json:"start,omitempty"`
	CheckedAt string `json:"checkedAt"`
}

func readinessPresentation(observation wire.RuntimeObservation, err error) readinessView {
	view := readinessView{Bootstrap: observation.Bootstrap.State.String(), Detail: observation.Bootstrap.Detail,
		BootstrapLabel: readinessLabel(observation.Bootstrap.State.String()),
		Capabilities:   []readinessRow{}, CheckedAt: time.Now().Format(time.RFC3339)}
	if err != nil {
		view.Error = err.Error()
	}
	for _, item := range observation.Capabilities {
		row := readinessRow{Capability: item.Request.Capability, Contract: strings.Join(item.Request.Contracts, ", "), Status: "unobserved"}
		if item.Result != nil {
			row.Status = item.Result.Status.String()
			if item.Result.Reference != nil {
				row.Provider = item.Result.Reference.Provider
			}
		}
		row.Name = readinessName(row.Contract)
		row.Label = readinessLabel(row.Status)
		view.Capabilities = append(view.Capabilities, row)
	}
	return view
}

func readinessName(contract string) string {
	names := map[string]string{
		"abstraction.logging/sink@1":   "Logging",
		"abstraction.config/reader@1":  "Configuration reads",
		"abstraction.config/editor@1":  "Configuration changes",
		"abstraction.job/acceptance@1": "Work submission",
		"abstraction.job/operations@1": "Work status and results",
	}
	if name := names[contract]; name != "" {
		return name
	}
	return contract
}

func readinessLabel(status string) string {
	labels := map[string]string{"unknown": "Unknown", "installed": "Installed", "starting": "Starting", "running": "Running",
		"resolved": "Ready", "unavailable": "Unavailable", "forbidden": "Access denied", "incompatible": "Contract not supported",
		"unmet_requirements": "Required guarantee unavailable", "not_ready": "Not ready", "invalid_request": "Invalid request", "unobserved": "Not checked"}
	if label := labels[status]; label != "" {
		return label
	}
	return status
}

// Installation observations and resolution share one caller budget. This is a
// read-only snapshot requested by the user; it never activates or repairs hosts.
func observeReadiness(ctx context.Context) readinessView {
	return collectReadiness(ctx, panelMachine(), bootstrap.ObserveInstalled)
}

// panelReadiness is the reading serveReadiness answers with. Tests replace it.
var panelReadiness = observeReadiness

func collectReadiness(ctx context.Context, machine *facade.Machine, installed func(context.Context) wire.BootstrapObservation) readinessView {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	evidence := installed(ctx)
	observation, err := machine.Observe(ctx, facade.DefaultStatusRequests(), evidence)
	view := readinessPresentation(observation, err)
	view.Explicit = panelExplicit
	return view
}

// serveReadiness answers the runtime reading. A GET only reads. A POST is
// the Panel page asking for OpenAbstractions to run: when the reading finds
// the installed runtime down, it starts the runtime once in the background
// and answers at once. The page keeps reading until the runtime answers.
func serveReadiness(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		rw.Header().Set("Allow", "GET, POST")
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	view := panelReadiness(r.Context())
	if r.Method == http.MethodPost && view.Error != "" && view.Explicit == nil {
		panelRuntimeStarts.begin(context.WithoutCancel(r.Context()))
	}
	if view.Error == "" {
		panelRuntimeStarts.answered()
	}
	view.Start = panelRuntimeStarts.reason()
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(rw).Encode(view)
}

// panelActivate starts the installed runtime the way the sign-in entry does,
// through bootstrap's activation of the selected installation. That
// activation answers ErrUpgradeInProgress while an installer replaces the
// installation. Tests replace it, because bootstrap refuses to start the
// installed runtime from a test binary.
var panelActivate = func(ctx context.Context) error {
	selection, err := core.SelectInstalled(ctx)
	if err != nil {
		return err
	}
	return core.ActivateInstalled(ctx, selection)
}

// runtimeStarts runs at most one start of the installed runtime at a time
// and keeps the reason the last one failed. The start keeps the request's
// values and outlives its answer; bootstrap bounds a start without a deadline
// by its own budget.
type runtimeStarts struct {
	mu      sync.Mutex
	running bool
	failed  string
	done    chan struct{} // closed when the running start ends
}

var panelRuntimeStarts runtimeStarts

func (s *runtimeStarts) begin(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return
	}
	s.running, s.failed, s.done = true, "", make(chan struct{})
	done := s.done
	go func() {
		err := panelActivate(ctx)
		s.mu.Lock()
		s.running = false
		if err != nil {
			s.failed = runtimeStartReason(err)
			slog.Warn("runtime start failed: {cause}", "component", "panel", "cause", err)
		}
		s.mu.Unlock()
		close(done)
	}()
}

// answered forgets the reason of an earlier failed start: the runtime
// answers now.
func (s *runtimeStarts) answered() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = ""
}

func (s *runtimeStarts) reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// runtimeStartReason is the sentence shown under the banner for a failed
// start. Only an installer that holds the start back has one; every other
// failure is in the log, and the page keeps its own "still not running" line.
func runtimeStartReason(err error) string {
	if errors.Is(err, core.ErrRemovalInProgress) {
		return "An installer is removing OpenAbstractions."
	}
	if errors.Is(err, core.ErrUpgradeInProgress) {
		return "An installer is updating OpenAbstractions. It starts when the installer finishes."
	}
	return ""
}
