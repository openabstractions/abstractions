package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// receiveUpgradeFile marks that this account's registered receivers were
// given their receiver-name permits. It is written once, after the pass.
const receiveUpgradeFile = "receive-grants-upgrade-v1"

// receiveUpgradeWhy is the reason the upgrade pass writes on each permit.
const receiveUpgradeWhy = "upgrade"

// registeredReceivers maps every registered app to its program: the
// receivers an earlier version delivered to. An entry still waiting for the
// person's Keep or being removed, and one this start registered after it
// waited for a Keep, is left out: the person never kept it.
func (d *applicationDirectory) registeredReceivers(ctx context.Context) (map[string]string, error) {
	if !d.lock(ctx) {
		return nil, ctx.Err()
	}
	defer d.unlock()
	receivers := map[string]string{}
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		for name, v := range legacy {
			if mark, ok := d.unconfirmed[name]; !ok || !mark.pendingOwnership() && !mark.Removing {
				receivers[name] = v.Program
			}
		}
		if d.v3 != nil {
			for name, entry := range d.v3.entries {
				if !entry.servesApplication(name) || entry.State == "pending" || entry.State == "removing" {
					delete(receivers, name)
					continue
				}
				if d.v3.files[name].Source.Program != "" {
					receivers[name] = d.v3.files[name].Source.Program
				}
			}
		}
		for name := range d.waitedAtOpen {
			delete(receivers, name)
		}
		return nil
	})
	return receivers, err
}

// registeredApplicationNames lists the names of the registered applications
// that are kept, in sorted order.
func (d *applicationDirectory) registeredApplicationNames(ctx context.Context) ([]string, error) {
	receivers, err := d.registeredReceivers(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(receivers))
	for name := range receivers {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// upgradeReceiverGrants runs once per state folder. Each registered app
// gets the application.receive permit on its name, written with reason
// upgrade, and nobody is asked. A name that already has a rule, allowed or
// blocked, keeps it. Names were unique registry keys, so no two apps
// collide. The pass is marked done only when every permit was written, so
// a failure retries at the next start; a person's later Remove stays.
func (d *applicationDirectory) upgradeReceiverGrants(ctx context.Context, permit func(subject rwire.Subject, name string) error) error {
	marker := filepath.Join(d.dir, receiveUpgradeFile)
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	receivers, err := d.registeredReceivers(ctx)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(receivers))
	for name := range receivers {
		names = append(names, name)
	}
	slices.Sort(names)
	var failed error
	for _, name := range names {
		if err := permit(rwire.Subject{Account: d.owner, Program: receivers[name]}, name); err != nil {
			slog.Warn("applications: the receiver name could not be carried over", "app", name, "error", err)
			failed = errors.Join(failed, err)
		}
	}
	if failed != nil {
		return failed
	}
	slog.Info("applications: receiver names carried over from the earlier version", "count", len(names))
	return os.WriteFile(marker, nil, 0o600)
}

// permitReceiverOnUpgrade writes the upgrade pass's permit for one app.
func (r *runtimeRights) permitReceiverOnUpgrade(subject rwire.Subject, name string) error {
	return r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: "app:" + name}, receiveUpgradeWhy)
}

// noteWaitedAtOpen records that this start registered name after an earlier
// version left it waiting for the person's Keep.
func (d *applicationDirectory) noteWaitedAtOpen(name string) {
	if d.waitedAtOpen == nil {
		d.waitedAtOpen = map[string]bool{}
	}
	d.waitedAtOpen[name] = true
}
