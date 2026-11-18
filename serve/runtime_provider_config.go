package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	cas "github.com/openabstractions/abstraction-cas/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Existing installation-marker metadata records only a completed conditional
// system removal. Its policy revision permits restoration only while no later
// person or concurrent policy edit has occurred. Uncertain gaps fail closed.
type configRemovedRule struct {
	Rule     appliedRule `json:"rule"`
	Revision string      `json:"revision"`
}

func (r *runtimeRights) markConfigRemoved(key appliedRule, revision string, clear string, previous string) error {
	return cas.ChangeLimit(r.marker, maxDefaultsMarker, func(data []byte) ([]byte, error) {
		marker, err := r.decodeMarker(data)
		if err != nil || marker.Applied == nil {
			return nil, errors.New("rights: invalid installation marker")
		}
		index := slices.IndexFunc(marker.ConfigRemoved, func(v configRemovedRule) bool { return v.Rule == key })
		if clear != "" {
			if index >= 0 && marker.ConfigRemoved[index].Revision == clear {
				marker.ConfigRemoved = slices.Delete(marker.ConfigRemoved, index, index+1)
			}
		} else if index >= 0 {
			marker.ConfigRemoved[index].Revision = revision
		} else {
			marker.ConfigRemoved = append(marker.ConfigRemoved, configRemovedRule{key, revision})
		}
		// Advance only metadata proved unchanged by this owner's exact CAS.
		// This lets one multi-key system removal/Keep complete as a batch.
		for i := range marker.ConfigRemoved {
			if marker.ConfigRemoved[i].Rule != key && marker.ConfigRemoved[i].Revision == previous {
				marker.ConfigRemoved[i].Revision = revision
			}
		}
		return json.Marshal(marker)
	})
}

func (r *runtimeRights) keepProviderConfig(ctx context.Context, program string, keys []string) error {
	if r == nil || r.policy == nil {
		return errors.New("config: rights unavailable")
	}
	if _, err := r.startMarker(); err != nil {
		return err
	}
	// Record factory custody before writing a rule. A crash can leave a
	// receipt without a row; receipt presence alone never authorizes a read.
	custody := defaultsMarker{ProviderConfig: make([]appliedRule, 0, len(keys))}
	for _, key := range keys {
		custody.ProviderConfig = append(custody.ProviderConfig, appliedRule{program, host.ConfigKeyReadAction, key})
	}
	if err := r.writeMarkerContext(ctx, custody); err != nil {
		return err
	}
	for _, key := range keys {
		marker, err := r.readMarkerContext(ctx)
		if err != nil {
			return err
		}
		target := appliedRule{program, host.ConfigKeyReadAction, key}
		for _, removed := range marker.ConfigRemoved {
			if removed.Rule != target {
				continue
			}
			if err := r.restoreProviderConfig(ctx, removed); err != nil && !errors.Is(err, errProviderConfigCustodyChanged) {
				return err
			}
		}
	}
	rules := make([]installationRule, 0, len(keys))
	for _, key := range keys {
		rules = append(rules, installationRule{host.ConfigKeyReadAction, key})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.installFor(ctx, []string{program}, rules)
}

func (r *runtimeRights) restoreProviderConfig(ctx context.Context, removed configRemovedRule) error {
	target := removed.Rule
	subject := rwire.Subject{Account: r.owner, Program: target.Program}
	current := r.policy.ReadRule(subject, target.Action, target.Resource)
	if current.Outcome != rwire.RuleReadOutcomeUnknown || current.Revision != removed.Revision {
		return nil
	}
	// The marker and the exact system removal are rechecked inside the
	// Rights edit. This reader never takes a registry or provider lock.
	authorize := func() error {
		readCtx, cancel := context.WithTimeout(ctx, rights.DecisionReadBudget)
		defer cancel()
		marker, available := r.automaticMarker(readCtx, nil, r.automaticReceipts.pending.Load())
		if !available || !slices.Contains(marker.ProviderConfig, target) || !slices.Contains(marker.ConfigRemoved, removed) {
			return errProviderConfigCustodyChanged
		}
		return ctx.Err()
	}
	permit := true
	edit, err := r.policy.ChangeRuleContext(ctx, removed.Revision, subject, target.Action, target.Resource,
		rights.RuleEdit{Permit: &permit, By: r.self(), Why: installationWhy}, authorize)
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		return err
	}
	return r.markConfigRemoved(target, edit.Revision, removed.Revision, removed.Revision)
}

func (r *runtimeRights) retireProviderConfig(ctx context.Context, keep map[appliedRule]bool) error {
	return r.retireProviderConfigChecked(ctx, keep, ctx.Err)
}

func (r *runtimeRights) retireProviderConfigChecked(ctx context.Context, keep map[appliedRule]bool, currentCustody func() error) error {
	if r == nil || r.policy == nil {
		return errors.New("config: rights unavailable")
	}
	marker, err := r.readMarker()
	if err != nil {
		return err
	}
	for _, target := range marker.ProviderConfig {
		if target.Action != host.ConfigKeyReadAction || keep[target] || (r.configReadDefault != nil && r.configReadDefault(target.Program, target.Resource)) {
			continue
		}
		subject := rwire.Subject{Account: r.owner, Program: target.Program}
		normalized, err := rights.NormalizeDecisionSubject(subject)
		if err != nil {
			return err
		}
		for attempt := 0; attempt < installationAttempts; attempt++ {
			current := r.policy.ReadRule(subject, target.Action, target.Resource)
			if current.Outcome != rwire.RuleReadOutcomeFound || current.Record == nil || !current.Record.Rule.Permit || current.Record.SetBy != r.self() || current.Record.Why != installationWhy {
				break
			}
			if current.Record.Rule.Subject != normalized || current.Record.Rule.Action != target.Action || current.Record.Rule.Resource != target.Resource {
				break
			}
			edit, err := r.policy.ChangeRuleContext(ctx, current.Revision, subject, target.Action, target.Resource, rights.RuleEdit{By: r.self(), Exact: true}, currentCustody)
			if err != nil {
				return err
			}
			if edit.Outcome == rwire.PolicyEditOutcomeConflict {
				if attempt == installationAttempts-1 {
					return errors.New("config: policy kept changing during grant retirement")
				}
				continue
			}
			if edit.Outcome != rwire.PolicyEditOutcomeApplied {
				return fmt.Errorf("config: retire grant: %s", edit.Outcome)
			}
			if err := r.markConfigRemoved(target, edit.Revision, "", current.Revision); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func (r *runtimeRights) removeProviderConfig(ctx context.Context, program string) error {
	marker, err := r.readMarker()
	if err != nil {
		return err
	}
	keep := map[appliedRule]bool{}
	for _, target := range marker.ProviderConfig {
		if target.Program != program {
			keep[target] = true
		}
	}
	return r.retireProviderConfig(ctx, keep)
}

var errProviderConfigCustodyChanged = errors.New("config: provider custody changed during grant retirement")

type providerConfigCustody struct {
	keep    map[appliedRule]bool
	dir     string
	index   []byte
	records []registrationProgramFile
}

// current rechecks the same publication and its hashed payloads while Rights
// owns its edit. These bounded reads acquire no directory or registry lock.
func (c providerConfigCustody) current(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, rights.DecisionReadBudget)
	defer cancel()
	indexPath := filepath.Join(c.dir, "index.json")
	index, err := cas.ReadLimitContext(ctx, indexPath, applicationV3IndexLimit)
	if err != nil || (index == nil) != (c.index == nil) || !bytes.Equal(index, c.index) {
		return errProviderConfigCustodyChanged
	}
	store := applicationV3Registrations{dir: c.dir}
	for _, record := range c.records {
		if _, err := store.readProgramFileBound(ctx, record, registrationRecordFileLimit); err != nil {
			return errProviderConfigCustodyChanged
		}
	}
	index, err = cas.ReadLimitContext(ctx, indexPath, applicationV3IndexLimit)
	if err != nil || (index == nil) != (c.index == nil) || !bytes.Equal(index, c.index) {
		return errProviderConfigCustodyChanged
	}
	return ctx.Err()
}

// Reconciliation uses one complete registry observation. Pending programs
// preserve the factory rows an unfinished Keep may need.
func (d *applicationDirectory) reconcileProviderConfigGrants(ctx context.Context) error {
	if d == nil || d.programConfigReconcile == nil {
		return nil
	}
	for attempt := 0; ; attempt++ {
		custody, err := d.readProviderConfigCustody(ctx)
		if err != nil {
			return err
		}
		err = d.programConfigReconcile(ctx, custody.keep, func() error { return custody.current(ctx) })
		if !errors.Is(err, errProviderConfigCustodyChanged) || attempt != 0 {
			return err
		}
	}
}

func (d *applicationDirectory) readProviderConfigCustody(ctx context.Context) (providerConfigCustody, error) {
	custody := providerConfigCustody{
		keep: map[appliedRule]bool{},
		dir:  filepath.Join(filepath.Dir(d.dir), "applications-v3", "registrations"),
	}
	if !d.lock(ctx) {
		return custody, ctx.Err()
	}
	defer d.unlock()
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		if d.v3 != nil {
			custody.dir, custody.index = d.v3.dir, slices.Clone(d.v3.indexRaw)
			for _, name := range d.v3.programKeys() {
				if ref, ok := d.v3.programFiles[name]; ok {
					custody.records = append(custody.records, ref)
				}
				custody.records = append(custody.records, d.v3.legacyProgramFiles[name]...)
				record, ok := d.v3.programRecord(name)
				source, has := d.v3.programSources[name]
				approval := d.v3.programApprovals[name]
				if !ok || !has || approval.Removing {
					continue
				}
				for _, facet := range record.Spec.Providers {
					condition := registrationConditionOf(d.v3, name, registration.FacetReference{Kind: registration.FacetKindProvider, Name: facet.Name})
					if condition.Disabled && !approval.Pending {
						continue
					}
					if source.MachineCore {
						if record.State == registration.StateEnabled && record.Verification != registration.VerificationChanged &&
							record.Verification != registration.VerificationMissing && machineCoreModelContext(source, facet) {
							for _, key := range hostdeclaration.ChatConfigKeys() {
								custody.keep[appliedRule{source.Program, host.ConfigKeyReadAction, key}] = true
							}
						}
						continue
					}
					for _, key := range facet.ConfigKeys {
						custody.keep[appliedRule{source.Program, host.ConfigKeyReadAction, key}] = true
					}
				}
			}
		}
		return nil
	})
	return custody, err
}
