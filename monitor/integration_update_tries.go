package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	facade "github.com/openabstractions/abstraction-facade/go"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The outcome of each integration update the update pass tries is one
// "integration update" record in the common log, written by the pass through
// the logging service. The Apps rows read the newest record of each upgrade
// code back through the logging reader, the way any app could. An update
// that waits for its app to close is no try, and neither is one whose
// package was neither beside Setup nor downloadable.

const (
	integrationUpdateMessage = "integration update"
	integrationUpdateUpgrade = "integration_update.upgrade_code"
	// integrationUpdateProduct is the product code of the release the
	// update installed or tried to install.
	integrationUpdateProduct = "integration_update.product"
	integrationUpdateOutcome = "integration_update.outcome"
	integrationUpdateReason  = "integration_update.reason"
	integrationUpdatePage    = 256
)

// integrationUpdateTry is the outcome of the last update of one installed
// integration package to one release: Updated, or the reason it failed.
type integrationUpdateTry struct {
	Product string
	Updated bool
	Reason  string
}

// integrationUpdateLogger writes the pass's records; tests replace it.
var integrationUpdateLogger = slog.Default

// recordIntegrationUpdateTries writes one record for each update the pass
// tried.
func recordIntegrationUpdateTries(ctx context.Context, results []setup.IntegrationMaintenance) {
	logger := integrationUpdateLogger()
	for _, result := range results {
		if result.Target == nil || result.Target.ProductCode == "" || errors.Is(result.Err, setup.ErrDesktopIntegrationRunning) ||
			errors.Is(result.Err, setup.ErrIntegrationPackageUnavailable) {
			continue
		}
		outcome, reason := "updated", ""
		if !result.Updated {
			if result.Err == nil {
				continue
			}
			outcome, reason = "failed", result.Err.Error()
		}
		logger.InfoContext(ctx, integrationUpdateMessage, "component", "setup",
			integrationUpdateUpgrade, result.Target.UpgradeCode, integrationUpdateProduct, result.Target.ProductCode,
			integrationUpdateOutcome, outcome, integrationUpdateReason, reason)
	}
}

// integrationUpdateScan is one Panel's progress through the history: each
// read continues from where the last stopped and a gap starts it again.
type integrationUpdateScan struct {
	mu     sync.Mutex
	cursor string
	tries  map[string]integrationUpdateTry
}

var integrationUpdateScans sync.Map // *servicePanel → *integrationUpdateScan

// integrationUpdateTries reads the newest try of each upgrade code up to the
// history's end. A history that cannot be read is logged and holds no try.
var integrationUpdateTries = func(p *servicePanel, ctx context.Context) map[string]integrationUpdateTry {
	found, _ := integrationUpdateScans.LoadOrStore(p, &integrationUpdateScan{})
	scan := found.(*integrationUpdateScan)
	scan.mu.Lock()
	defer scan.mu.Unlock()
	if err := scan.advance(ctx); err != nil {
		slog.Warn("the integration update records are unreadable; the rows read no try: {cause}", "component", "apps", "cause", err)
		return nil
	}
	out := make(map[string]integrationUpdateTry, len(scan.tries))
	for code, try := range scan.tries {
		out[code] = try
	}
	return out
}

func (s *integrationUpdateScan) advance(ctx context.Context) error {
	reader, err := panelMachine().ResolveLoggingReader(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	if s.tries == nil {
		s.tries = map[string]integrationUpdateTry{}
	}
	restarted := false
	for {
		page, err := reader.WithContext(ctx).Read(s.cursor, integrationUpdatePage, logPageBytes)
		if err != nil {
			return err
		}
		if page.Outcome == wire.PageOutcomeGap && !restarted {
			s.cursor, s.tries, restarted = "", map[string]integrationUpdateTry{}, true
			continue
		}
		if page.Outcome != wire.PageOutcomePage {
			return errors.New(page.Outcome.String())
		}
		for _, record := range page.Records {
			if record.Msg != integrationUpdateMessage || record.Attrs[integrationUpdateUpgrade] == "" || !presentRecord(record).Author {
				continue
			}
			s.tries[strings.ToUpper(record.Attrs[integrationUpdateUpgrade])] = integrationUpdateTry{
				Product: record.Attrs[integrationUpdateProduct],
				Updated: record.Attrs[integrationUpdateOutcome] == "updated",
				Reason:  record.Attrs[integrationUpdateReason]}
		}
		if page.Next != "" {
			s.cursor = page.Next
		}
		if page.AtEnd || page.Next == "" {
			return nil
		}
	}
}

// failedTry is the reason the last update to target failed, "" when the
// history holds no failed try of that release.
func failedTry(tries map[string]integrationUpdateTry, target *setup.IntegrationRelease) (string, bool) {
	if target == nil {
		return "", false
	}
	try, ok := tries[strings.ToUpper(target.UpgradeCode)]
	if !ok || try.Updated || !strings.EqualFold(try.Product, target.ProductCode) {
		return "", false
	}
	return try.Reason, true
}
