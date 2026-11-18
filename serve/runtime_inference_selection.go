package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

const selectionFile = "selection.json"

type selectionRecord struct {
	Account  string                  `json:"account"`
	Program  string                  `json:"program"`
	Policy   iwire.SelectionPolicyV2 `json:"policy"`
	Revision string                  `json:"revision"`
	// ChosenBy is chosenByOA on an account default an earlier version wrote,
	// where either Setup or the person could have chosen it. A save clears it.
	ChosenBy string `json:"chosen_by,omitempty"`
}

// chosenByOA marks a record OA may look past when none of its candidates is
// here.
const chosenByOA = "oa"

type selectionIndex struct {
	Version int               `json:"version"`
	Next    uint64            `json:"next"`
	Records []selectionRecord `json:"records"`
	// Marked is true once the earlier account defaults carry chosenByOA.
	Marked bool `json:"earlier_marked,omitempty"`
}

// markEarlierDefaults marks each account default of a store not yet marked
// as chosen by OA, once, and returns the records it marked.
func (index *selectionIndex) markEarlierDefaults() []selectionRecord {
	if index.Marked {
		return nil
	}
	index.Marked = true
	var marked []selectionRecord
	for i := range index.Records {
		if index.Records[i].Program == "" {
			index.Records[i].ChosenBy = chosenByOA
			marked = append(marked, index.Records[i])
		}
	}
	return marked
}

func logMarkedDefaults(marked []selectionRecord) {
	for _, record := range marked {
		slog.Info("inference: an account default from an earlier version is now OA's choice; a save on the Models page makes it the person's",
			"policy", record.Policy.Name, "model", record.Policy.Candidates[0].Model, "revision", record.Revision)
	}
}

func decodeSelection(raw []byte) (selectionIndex, error) {
	index := selectionIndex{Version: 1, Records: []selectionRecord{}}
	if len(raw) == 0 {
		return index, nil
	}
	if err := json.Unmarshal(raw, &index); err != nil || index.Version != 1 {
		return selectionIndex{}, errors.New("inference: invalid selection index")
	}
	return index, nil
}

// A missing CAS value is virgin state. A present snapshot must carry every
// persisted field and valid records before it can prove a policy is absent.
func decodeEffectiveSelection(raw []byte) (selectionIndex, error) {
	index := selectionIndex{Version: 1, Records: []selectionRecord{}}
	if raw == nil {
		return index, nil
	}
	invalid := errors.New("inference: invalid effective selection index")
	var stored struct {
		Version *int               `json:"version"`
		Next    *uint64            `json:"next"`
		Records *[]json.RawMessage `json:"records"`
		Marked  bool               `json:"earlier_marked"`
	}
	if json.Unmarshal(raw, &stored) != nil || stored.Version == nil || *stored.Version != 1 || stored.Next == nil || stored.Records == nil || len(*stored.Records) > 128 {
		return selectionIndex{}, invalid
	}
	index.Next = *stored.Next
	index.Marked = stored.Marked
	for _, encoded := range *stored.Records {
		var record struct {
			Account  *string                  `json:"account"`
			Program  *string                  `json:"program"`
			Policy   *iwire.SelectionPolicyV2 `json:"policy"`
			Revision *string                  `json:"revision"`
			ChosenBy string                   `json:"chosen_by"`
		}
		if json.Unmarshal(encoded, &record) != nil || record.Account == nil || *record.Account == "" || record.Program == nil ||
			(*record.Program != "" && !identity.ValidSubjectProgram(*record.Program)) || record.Policy == nil || validSelectionPolicyV2(*record.Policy) != "" || record.Revision == nil || *record.Revision == "" {
			return selectionIndex{}, invalid
		}
		scope := inference.Subject{Account: *record.Account, Program: *record.Program}
		if index.find(scope, record.Policy.Name) >= 0 {
			return selectionIndex{}, invalid
		}
		index.Records = append(index.Records, selectionRecord{Account: *record.Account, Program: *record.Program, Policy: *record.Policy, Revision: *record.Revision, ChosenBy: record.ChosenBy})
	}
	return index, nil
}

func (index *selectionIndex) find(subject inference.Subject, name string) int {
	for i, record := range index.Records {
		if record.Account == subject.Account && (record.Program == "" && subject.Program == "" || oasetup.SamePrograms(record.Program, subject.Program)) && record.Policy.Name == name {
			return i
		}
	}
	return -1
}

func (o *inferenceOperator) selectionScopeV2(ctx context.Context, caller inference.Subject, target string) (inference.Subject, string) {
	if caller.Account == "" || caller.Program == "" || caller.Account != o.credentials.owner {
		return inference.Subject{}, "forbidden"
	}
	if target == "" {
		target = caller.Program
	}
	if !identity.ValidSubjectProgram(target) {
		return inference.Subject{}, "invalid"
	}
	target = identity.NormalizeSubjectProgram(target)
	action := inference.ActionSelectionManage
	if !oasetup.SamePrograms(target, caller.Program) {
		action = inference.ActionSelectionManageFor
	}
	if word := o.gate(ctx, caller, action); word != "" {
		return inference.Subject{}, word
	}
	return inference.Subject{Account: caller.Account, Program: target}, ""
}

func validSelectionPolicyV2(policy iwire.SelectionPolicyV2) string {
	if !inferenceHostName.MatchString(policy.Name) {
		return "name"
	}
	if len(policy.Candidates) < 1 || len(policy.Candidates) > 8 {
		return "candidates"
	}
	seen := map[string]bool{}
	for _, candidate := range policy.Candidates {
		if candidate.Model == "" || len(candidate.Model) > 256 || strings.TrimSpace(candidate.Model) != candidate.Model {
			return "candidate.model"
		}
		switch candidate.Placement {
		case iwire.CandidatePlacementLocal:
			if candidate.Credential != "" {
				return "candidate.credential"
			}
		case iwire.CandidatePlacementHosted:
			if !validCredentialName(candidate.Credential) {
				return "candidate.credential"
			}
		default:
			return "candidate.placement"
		}
		if candidate.Provider != "" && !inferenceHostName.MatchString(candidate.Provider) {
			return "candidate.provider"
		}
		key := candidate.Placement.String() + "\x00" + candidate.Model + "\x00" + candidate.Credential + "\x00" + candidate.Provider
		if seen[key] {
			return "candidate.duplicate"
		}
		seen[key] = true
	}
	return ""
}

func (o *inferenceOperator) selectionPath() string { return filepath.Join(o.dir, selectionFile) }

func (o *inferenceOperator) ResolveSelectionV2(ctx context.Context, subject inference.Subject, name string) (iwire.SelectionPolicyV2, bool, error) {
	record, found, err := o.resolveSelectionRecord(ctx, subject, name, false)
	return record.Policy, found, err
}

// resolveSelectionRecord is the one answer to a request without a model and
// to ReadEffective. A record the person saved stays as saved. A record OA
// chose keeps its candidates that are here; past them comes OA's pick. A
// request keeps the candidates not here in front, for its walk to report
// them; a read drops them and names what runs. OA's pick alone carries an
// empty revision.
func (o *inferenceOperator) resolveSelectionRecord(ctx context.Context, subject inference.Subject, name string, read bool) (selectionRecord, bool, error) {
	record, found, err := o.effectiveSelectionRecordV2(ctx, subject, name)
	if err != nil || !found || record.ChosenBy != chosenByOA || record.Revision == "" {
		return record, found, err
	}
	profile, ok := selectionNameProfile(name)
	if !ok || o.router == nil {
		return record, true, nil
	}
	here := make([]iwire.SelectionCandidateV2, 0, len(record.Policy.Candidates))
	for _, candidate := range record.Policy.Candidates {
		present, err := o.candidateHere(ctx, candidate, profile)
		if err != nil {
			return selectionRecord{}, false, err
		}
		if present {
			here = append(here, candidate)
		}
	}
	if len(here) == len(record.Policy.Candidates) {
		return record, true, nil
	}
	pick, picked, err := o.localSelectionDefault(ctx, subject, name, profile)
	if err != nil {
		return selectionRecord{}, false, err
	}
	if read {
		if len(here) > 0 {
			record.Policy.Candidates = here
			return record, true, nil
		}
		return pick, picked, nil
	}
	if picked && len(here) == 0 && len(record.Policy.Candidates) < 8 {
		record.Policy.Candidates = append(slices.Clone(record.Policy.Candidates), pick.Policy.Candidates[0])
	}
	return record, true, nil
}

// candidateHere is false only for a local candidate no host on this PC
// or a paired one lists for the profile while every such host has a current
// list. A host that is starting, updating or asleep keeps its candidate.
func (o *inferenceOperator) candidateHere(ctx context.Context, candidate iwire.SelectionCandidateV2, profile string) (bool, error) {
	if candidate.Placement != iwire.CandidatePlacementLocal {
		return true, nil
	}
	decision, states, err := o.router.RouteWithHostStates(ctx, router.Request{Model: candidate.Model, Profile: profile})
	if err != nil {
		return false, err
	}
	return decision.Verdict != router.NotOnDisk || !router.EveryLocalListing(states), nil
}

// selectionNameProfile is the profile a policy name stands for: a profile
// name itself or the generic oa-<profile>-default.
func selectionNameProfile(name string) (string, bool) {
	if slices.Contains(selectionProfiles, name) {
		return name, true
	}
	return selectionConventionProfile(name)
}

// effectiveSelectionRecordV2 is shared by inference and the pure self read.
// One decoded store snapshot owns precedence and the selected record revision.
func (o *inferenceOperator) effectiveSelectionRecordV2(ctx context.Context, subject inference.Subject, name string) (selectionRecord, bool, error) {
	if subject.Account == "" || subject.Program == "" || subject.Account != o.credentials.owner {
		return selectionRecord{}, false, errors.New("caller")
	}
	index, err := o.markedSelectionIndex(ctx)
	if err != nil {
		return selectionRecord{}, false, err
	}
	i := index.find(subject, name)
	if i < 0 {
		// A decoded index proves absence. Failures above never reach defaults.
		i = index.find(inference.Subject{Account: subject.Account}, name)
	}
	if i < 0 {
		// A generic policy nobody set follows its profile's account default,
		// the one Setup writes (INF-R1): Setup's chat model reaches every app
		// that asks for oa-chat-default without naming an app.
		if profile, ok := selectionConventionProfile(name); ok {
			if j := index.find(inference.Subject{Account: subject.Account}, profile); j >= 0 {
				record := index.Records[j]
				record.Policy.Name = name
				return record, true, nil
			}
			return o.localSelectionDefault(ctx, subject, name, profile)
		}
		return selectionRecord{}, false, nil
	}
	return index.Records[i], true, nil
}

// markedSelectionIndex reads the store. A store an earlier version wrote
// gets its account defaults marked first, in one atomic change. A store that
// cannot be read or decoded changes nothing.
func (o *inferenceOperator) markedSelectionIndex(ctx context.Context) (selectionIndex, error) {
	raw, err := cas.ReadLimitContext(ctx, o.selectionPath(), 1<<20)
	if err != nil {
		return selectionIndex{}, err
	}
	index, err := decodeEffectiveSelection(raw)
	if err != nil || raw == nil || index.Marked {
		return index, err
	}
	// The index as marked serves this request when the write fails.
	inMemory := index
	inMemoryMarks := inMemory.markEarlierDefaults()
	var marked []selectionRecord
	err = cas.ChangeLimitContext(ctx, o.selectionPath(), 1<<20, func(current []byte) ([]byte, error) {
		var err error
		if index, err = decodeEffectiveSelection(current); err != nil {
			return nil, err
		}
		if index.Marked {
			marked = nil
			return current, nil
		}
		marked = index.markEarlierDefaults()
		return json.Marshal(index)
	})
	if err != nil {
		if ctx.Err() != nil {
			return selectionIndex{}, err
		}
		slog.Warn("inference: the selection store's mark was not written; this request uses it from memory", "cause", err)
		logMarkedDefaults(inMemoryMarks)
		return inMemory, nil
	}
	logMarkedDefaults(marked)
	return index, nil
}

// localSelectionDefault reads only local offers and grants the caller already
// holds. Choosing a candidate leaves the usual admission and routing checks
// in place for the eventual request.
func (o *inferenceOperator) localSelectionDefault(ctx context.Context, subject inference.Subject, name, profile string) (selectionRecord, bool, error) {
	if o.router == nil {
		return selectionRecord{}, false, nil
	}
	offers, _, err := o.router.OfferContext(ctx, router.Request{Profile: profile, Placement: router.PlacementLocal})
	if err != nil {
		return selectionRecord{}, false, err
	}
	localHosts := make(map[string]bool)
	for _, host := range o.router.Hosts() {
		localHosts[host.Name] = !host.Hosted && host.Wire != router.WireRemote && host.BindingID != ""
	}
	caller := cwire.Subject{Account: subject.Account, Program: subject.Program}
	var choices []localChoice
	for _, offer := range offers {
		var allowed []string
		for _, server := range offer.Servers {
			if !localHosts[server] {
				continue
			}
			outcome, err := o.credentials.decideQuietly(ctx, caller, inference.ActionComplete, inference.ResourceHost(server))
			if err != nil {
				return selectionRecord{}, false, err
			}
			switch outcome {
			case rwire.DecisionOutcomePermitted.String():
				allowed = append(allowed, server)
			case rwire.DecisionOutcomeDenied.String(), rwire.DecisionOutcomeNotGranted.String():
			default:
				return selectionRecord{}, false, errors.New("inference: local offer authorization unavailable")
			}
		}
		if len(allowed) == 0 {
			continue
		}
		for _, alias := range offer.Names {
			// Offers enumerate names and servers for the family separately.
			// Resolve the alias among the permitted servers to prove the pair.
			decision, _, err := o.router.RouteContext(ctx, router.Request{Model: alias, Hosts: &allowed, Profile: profile})
			if err != nil {
				return selectionRecord{}, false, err
			}
			if decision.Verdict == router.Resident || decision.Verdict == router.WouldLoad {
				choices = append(choices, localChoice{host: decision.Host, model: decision.Model, family: decision.Family})
				break
			}
		}
	}
	if len(choices) == 0 {
		return selectionRecord{}, false, ctx.Err()
	}
	choice := o.orderLocalChoices(profile, choices)[0]
	policy := iwire.SelectionPolicyV2{Name: name, Candidates: []iwire.SelectionCandidateV2{
		{Model: choice.model, Provider: choice.host, Placement: iwire.CandidatePlacementLocal},
	}}
	return selectionRecord{Policy: policy}, true, ctx.Err()
}

// localChoice is one local model OA may pick for a profile.
type localChoice struct {
	host, model, family string
	lastRun             bool
	// fitBytes is the model's weights when they fit whole in the
	// accelerator's memory, zero when they do not or either fact is unknown.
	fitBytes int64
	digest   string
}

// orderLocalChoices orders OA's pick by facts the runtime holds: the model
// this account last ran for the profile, then the largest whose weights fit
// whole in the accelerator's memory, then the smallest content digest. Names
// break no tie before the digest does.
func (o *inferenceOperator) orderLocalChoices(profile string, choices []localChoice) []localChoice {
	lastHost, lastModel := o.journal.LastCompleted(profile)
	loaded := map[string]int64{}
	hosts, _, _, _, _ := o.router.CommittedResidency()
	for _, host := range hosts {
		for _, resident := range host.Residents {
			loaded[host.Host+"\x00"+resident.Model] = resident.Bytes
		}
	}
	families, _ := o.router.CommittedModels()
	digests, weights := familyFacts(families, o.router.Held())
	var pool int64
	if o.cardPool != nil {
		pool = o.cardPool()
	}
	for i := range choices {
		c := &choices[i]
		c.lastRun = c.model == lastModel && (lastHost == "" || c.host == lastHost)
		size := weights[c.family]
		if size == 0 {
			size = loaded[c.host+"\x00"+c.model]
		}
		if pool > 0 && size > 0 && size <= pool {
			c.fitBytes = size
		}
		c.digest = digests[c.family]
	}
	sortLocalChoices(choices)
	return choices
}

// familyFacts reads, per family, the smallest content digest among its
// objects and the bytes of all its parts the stores report together.
func familyFacts(families []router.Family, held []router.HeldObject) (map[string]string, map[string]int64) {
	digests := map[string]string{}
	weights := map[string]int64{}
	owner := map[string]string{}
	for _, family := range families {
		for _, object := range family.Objects {
			if object.Digest != "" {
				owner["d\x00"+object.Digest] = family.Family
				if digests[family.Family] == "" || object.Digest < digests[family.Family] {
					digests[family.Family] = object.Digest
				}
			}
			if name := cmp.Or(object.Object, object.Name); name != "" {
				owner["n\x00"+object.Store+"\x00"+name] = family.Family
			}
		}
	}
	counted := map[string]bool{}
	for _, object := range held {
		if object.Size <= 0 {
			continue
		}
		family := ""
		if object.Digest != "" {
			family = owner["d\x00"+object.Digest]
		}
		if family == "" {
			name := object.Object
			if name == "" && len(object.Names) > 0 {
				name = object.Names[0]
			}
			family = owner["n\x00"+object.Store+"\x00"+name]
		}
		key := family + "\x00" + cmp.Or(object.Digest, object.Store+"\x00"+object.Manifest+"\x00"+strconv.Itoa(object.Entry))
		if family == "" || counted[key] {
			continue
		}
		counted[key] = true
		weights[family] += object.Size
	}
	return digests, weights
}

func sortLocalChoices(choices []localChoice) {
	slices.SortStableFunc(choices, func(a, b localChoice) int {
		switch {
		case a.lastRun != b.lastRun:
			if a.lastRun {
				return -1
			}
			return 1
		case a.fitBytes != b.fitBytes:
			return cmp.Compare(b.fitBytes, a.fitBytes)
		case (a.digest == "") != (b.digest == ""):
			if a.digest != "" {
				return -1
			}
			return 1
		case a.digest != b.digest:
			return strings.Compare(a.digest, b.digest)
		}
		return strings.Compare(a.host+"\x00"+a.model, b.host+"\x00"+b.model)
	})
}

// selectionProfiles are the modalities a generic policy name may carry.
var selectionProfiles = []string{"chat", "image", "embed", "transcription", "speech", "live", "video"}

// selectionConventionProfile reads a generic policy name, oa-<profile>-default
// (the chat and image conventions apps use when their manifest declares no
// policy names), as its profile.
func selectionConventionProfile(name string) (string, bool) {
	profile, ok := strings.CutPrefix(name, "oa-")
	if !ok {
		return "", false
	}
	if profile, ok = strings.CutSuffix(profile, "-default"); !ok {
		return "", false
	}
	for _, known := range selectionProfiles {
		if profile == known {
			return profile, true
		}
	}
	return "", false
}

func (o *inferenceOperator) ReadEffective(ctx context.Context, caller inference.Subject, name string) iwire.SelectionReadV2 {
	scope, own := o.ownSelectionScope(caller, "")
	if !own {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeForbidden}
	}
	if !inferenceHostName.MatchString(name) {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeInvalid}
	}
	record, found, err := o.resolveSelectionRecord(ctx, scope, name, true)
	if err != nil {
		o.report(err)
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeUnavailable}
	}
	if !found {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeUnknown}
	}
	return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeFound, Revision: record.Revision, Policy: &record.Policy}
}

// Account defaults use an internal empty program scope. Public program methods
// always bind or validate an executable before reaching the shared store.
func (o *inferenceOperator) accountDefaultScope(ctx context.Context, caller inference.Subject) (inference.Subject, string) {
	if word := o.gate(ctx, caller, inference.ActionSelectionManageFor); word != "" {
		return inference.Subject{}, word
	}
	return inference.Subject{Account: caller.Account}, ""
}

func (o *inferenceOperator) ReadAccountDefault(ctx context.Context, caller inference.Subject, name string) iwire.SelectionReadV2 {
	scope, word := o.accountDefaultScope(ctx, caller)
	if word != "" {
		return iwire.SelectionReadV2{Outcome: selectionReadRefusal(word)}
	}
	if !inferenceHostName.MatchString(name) {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeInvalid}
	}
	return o.readSelectionScopeV2(ctx, scope, name)
}

func (o *inferenceOperator) PutAccountDefault(ctx context.Context, caller inference.Subject, expected string, policy iwire.SelectionPolicyV2) iwire.SelectionChange {
	if len(expected) > 256 {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeInvalid, Reason: "revision"}
	}
	scope, word := o.accountDefaultScope(ctx, caller)
	if word != "" {
		return iwire.SelectionChange{Outcome: inferenceEditRefusal(word)}
	}
	return o.putSelectionScopeV2(ctx, scope, expected, policy)
}

func (o *inferenceOperator) DeleteAccountDefault(ctx context.Context, caller inference.Subject, expected, name string) iwire.SelectionChange {
	if len(expected) > 256 {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeInvalid, Reason: "revision"}
	}
	scope, word := o.accountDefaultScope(ctx, caller)
	if word != "" {
		return iwire.SelectionChange{Outcome: inferenceEditRefusal(word)}
	}
	return o.deleteSelectionScopeV2(ctx, scope, expected, name)
}

func selectionReadRefusal(word string) iwire.SelectionReadOutcome {
	if word == "forbidden" {
		return iwire.SelectionReadOutcomeForbidden
	}
	return iwire.SelectionReadOutcomeUnavailable
}

// ownSelectionScope is the caller's own policy namespace when targetProgram
// is empty or names the caller's bound program: a program reads its own
// policies with no grant (INF-R1; VISION 2026-09-17, ownership scopes a
// program's own records). The scope is the bound program, never the target's
// spelling.
func (o *inferenceOperator) ownSelectionScope(caller inference.Subject, targetProgram string) (inference.Subject, bool) {
	if caller.Account == "" || caller.Program == "" || caller.Account != o.credentials.owner {
		return inference.Subject{}, false
	}
	if targetProgram != "" && !oasetup.SamePrograms(targetProgram, caller.Program) {
		return inference.Subject{}, false
	}
	return inference.Subject{Account: caller.Account, Program: caller.Program}, true
}

func (o *inferenceOperator) ReadSelectionV2(ctx context.Context, caller inference.Subject, targetProgram, name string) iwire.SelectionReadV2 {
	scope, own := o.ownSelectionScope(caller, targetProgram)
	word := ""
	if !own {
		scope, word = o.selectionScopeV2(ctx, caller, targetProgram)
	}
	if word == "invalid" {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeInvalid}
	}
	if word != "" {
		return iwire.SelectionReadV2{Outcome: selectionReadRefusal(word)}
	}
	if !inferenceHostName.MatchString(name) {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeInvalid}
	}
	return o.readSelectionScopeV2(ctx, scope, name)
}

func (o *inferenceOperator) readSelectionScopeV2(ctx context.Context, scope inference.Subject, name string) iwire.SelectionReadV2 {
	raw, err := cas.ReadLimitContext(ctx, o.selectionPath(), 1<<20)
	if err != nil {
		o.report(err)
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeUnavailable}
	}
	index, err := decodeSelection(raw)
	if err != nil {
		o.report(err)
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeUnavailable}
	}
	i := index.find(scope, name)
	if i < 0 {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeUnknown}
	}
	record := index.Records[i]
	return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeFound, Revision: record.Revision, Policy: &record.Policy}
}

func (o *inferenceOperator) PutSelectionV2(ctx context.Context, caller inference.Subject, targetProgram, expected string, policy iwire.SelectionPolicyV2) iwire.SelectionChange {
	scope, word := o.selectionScopeV2(ctx, caller, targetProgram)
	if word == "invalid" {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeInvalid, Reason: "program"}
	}
	if word != "" {
		return iwire.SelectionChange{Outcome: inferenceEditRefusal(word)}
	}
	return o.putSelectionScopeV2(ctx, scope, expected, policy)
}

func (o *inferenceOperator) putSelectionScopeV2(ctx context.Context, scope inference.Subject, expected string, policy iwire.SelectionPolicyV2) iwire.SelectionChange {
	if field := validSelectionPolicyV2(policy); field != "" {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeInvalid, Reason: field}
	}
	change := iwire.SelectionChange{}
	var marked []selectionRecord
	err := cas.ChangeLimitContext(ctx, o.selectionPath(), 1<<20, func(raw []byte) ([]byte, error) {
		index, err := decodeSelection(raw)
		if err != nil {
			return nil, err
		}
		marked = index.markEarlierDefaults()
		i := index.find(scope, policy.Name)
		current := ""
		if i >= 0 {
			current = index.Records[i].Revision
		}
		if expected != current {
			change = iwire.SelectionChange{Outcome: iwire.EditOutcomeConflict, Revision: current, Reason: "revision"}
			return raw, nil
		}
		if i < 0 && len(index.Records) >= 128 {
			change = iwire.SelectionChange{Outcome: iwire.EditOutcomeInvalid, Reason: "capacity"}
			return raw, nil
		}
		index.Next++
		revision := fmt.Sprintf("selection-v1:%016x", index.Next)
		record := selectionRecord{Account: scope.Account, Program: scope.Program, Policy: policy, Revision: revision}
		if i >= 0 {
			index.Records[i] = record
		} else {
			index.Records = append(index.Records, record)
		}
		change = iwire.SelectionChange{Outcome: iwire.EditOutcomeApplied, Revision: revision}
		return json.Marshal(index)
	})
	if err != nil {
		o.report(err)
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	if change.Outcome == iwire.EditOutcomeApplied {
		logMarkedDefaults(marked)
	}
	return change
}

func (o *inferenceOperator) DeleteSelectionV2(ctx context.Context, caller inference.Subject, targetProgram, expected, name string) iwire.SelectionChange {
	scope, word := o.selectionScopeV2(ctx, caller, targetProgram)
	if word == "invalid" {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeInvalid, Reason: "program"}
	}
	if word != "" {
		return iwire.SelectionChange{Outcome: inferenceEditRefusal(word)}
	}
	return o.deleteSelectionScopeV2(ctx, scope, expected, name)
}

func (o *inferenceOperator) deleteSelectionScopeV2(ctx context.Context, scope inference.Subject, expected, name string) iwire.SelectionChange {
	if !inferenceHostName.MatchString(name) {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeInvalid, Reason: "name"}
	}
	change := iwire.SelectionChange{}
	var marked []selectionRecord
	err := cas.ChangeLimitContext(ctx, o.selectionPath(), 1<<20, func(raw []byte) ([]byte, error) {
		index, err := decodeSelection(raw)
		if err != nil {
			return nil, err
		}
		marked = index.markEarlierDefaults()
		i := index.find(scope, name)
		current := ""
		if i >= 0 {
			current = index.Records[i].Revision
		}
		if expected != current {
			change = iwire.SelectionChange{Outcome: iwire.EditOutcomeConflict, Revision: current, Reason: "revision"}
			return raw, nil
		}
		if i < 0 {
			change = iwire.SelectionChange{Outcome: iwire.EditOutcomeUnknown}
			return raw, nil
		}
		index.Records = append(index.Records[:i], index.Records[i+1:]...)
		index.Next++
		change = iwire.SelectionChange{Outcome: iwire.EditOutcomeApplied, Revision: fmt.Sprintf("selection-v1:%016x", index.Next)}
		return json.Marshal(index)
	})
	if err != nil {
		o.report(err)
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	if change.Outcome == iwire.EditOutcomeApplied {
		logMarkedDefaults(marked)
	}
	return change
}
