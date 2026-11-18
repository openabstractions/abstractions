package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-provider-kit/go/engineproc"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/host"
	modelhostservice "github.com/openabstractions/abstraction-provider-modelhost/go/service"
	resourceclient "github.com/openabstractions/abstraction-resource/go/client"
	"github.com/openabstractions/abstraction-resource/go/holder"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

// caseShare is the engine-control demo on one machine (ENGINE-CONTROL-DEMO).
const caseShare = "share"

// engineShare is the share case's second engine package: its folder, its
// parts and options, and the folder its records are kept in.
type engineShare struct {
	dir      string
	parts    map[string]string
	options  map[string]string
	evidence string
}

// share is the engine-control demo between two programs on one card. The
// checked package's engine holds the card under modelhostd's lease. This
// command then hosts the second package's engine under a lease of its own,
// through the holder every OA provider uses, and asks for more than is free
// beside the first engine and no more than its yield frees. The broker asks
// modelhostd to yield (RES-L9) and confirms the bytes freed; the second
// engine draws a picture. The card's holders before and after, measured by
// the runtime's instrument and credited to each lease (RES-T1), and the
// broker's resource.freed record are the demo's three records.
func (c *engineCheck) share() {
	if c.shared.dir == "" {
		return
	}
	if !c.passed(inference.ChatV3Contract) {
		c.set(caseShare, engineIncomplete, "the share case loads the checked engine through chat@3, which did not pass")
		return
	}
	// The command's budget bounds the case.
	ctx := c.w.ctx
	second, err := modelhost.OpenIPCPackage(c.shared.dir, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		c.set(caseShare, engineFail, "the second package: %v", err)
		return
	}
	if !slices.Contains(second.Manifest.Serves, imageContract) {
		c.set(caseShare, engineIncomplete, "the second package %s serves no %s", second.Name(), imageContract)
		return
	}
	engine, err := c.shareEngine(ctx, second)
	if err != nil {
		c.set(caseShare, engineIncomplete, "the second package's engine: %v", err)
		return
	}
	if _, _, err := c.chat(ctx, "Are you loaded?"); err != nil {
		c.set(caseShare, engineFail, "loading the checked engine: %v", err)
		return
	}
	first, err := c.engineLease(ctx)
	if err != nil || first == "" {
		c.set(caseShare, engineFail, "the checked engine holds no lease on %s (%v)", c.resource, err)
		return
	}
	if err := c.permit(c.self, resourceservice.ActionHold, c.resource); err != nil {
		c.set(caseShare, engineIncomplete, "the rule for this command: %v", err)
		return
	}
	table, err := c.machine.ResolveResourceTable(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(caseShare, engineIncomplete, "the resource table: %v", err)
		return
	}
	before, err := table.HoldersContext(ctx, c.resource, true)
	if err != nil {
		c.set(caseShare, engineIncomplete, "the resource table: %v", err)
		return
	}
	grant := grantOf(before, first)
	amount := before.Capacity - before.Held + grant/2
	if before.Capacity <= 0 || grant <= 0 || heldBy(before, first) <= 0 || amount <= 0 {
		c.set(caseShare, engineIncomplete, "%s reads capacity %d and credits the checked engine's lease %s with %d bytes under a grant of %d; the share case needs both measured",
			before.Instrument, before.Capacity, first, heldBy(before, first), grant)
		return
	}
	leases, err := c.machine.ResolveResourceLeases(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(caseShare, engineIncomplete, "the runtime's leases: %v", err)
		return
	}
	h, err := holder.New(holder.Options{Leases: leases, Resource: c.resource, Idle: time.Hour, Wait: time.Minute,
		OnError: c.diagnose, Label: func(string) string { return second.Name() }})
	if err != nil {
		c.set(caseShare, engineIncomplete, "the second engine's holder: %v", err)
		return
	}
	runCtx, stopRun := context.WithCancel(ctx)
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		h.Run(runCtx)
	}()
	defer func() {
		h.Unload(second.Name(), "share case done")
		stopRun()
		<-ran
		h.Close()
	}()
	err = h.Ensure(ctx, second.Name(), func() (holder.Component, error) {
		return holder.Component{Amount: amount, Start: engine.Start}, nil
	})
	if err != nil {
		c.set(caseShare, engineFail, "the second engine asked for %d bytes of %s beside the checked engine's %d: %v", amount, c.resource, heldBy(before, first), err)
		return
	}
	picture, err := c.sharePicture(ctx, engine, second.Name())
	if err != nil {
		c.set(caseShare, engineFail, "the second engine's picture: %v", err)
		return
	}
	after, err := table.HoldersContext(ctx, c.resource, true)
	if err != nil {
		c.set(caseShare, engineIncomplete, "the resource table: %v", err)
		return
	}
	granted := ""
	for _, row := range after.Holders {
		if row.Evidence == resourceclient.EvidenceClaimed && row.Lease != "" && identity.SameSubjectProgram(row.Program, c.self) {
			granted = row.Lease
		}
	}
	freed, err := c.freedRecord(ctx, first, granted, before.Observed, after.Observed)
	if err != nil {
		c.set(caseShare, engineFail, "the broker's record of the yield: %v", err)
		return
	}
	if heldBy(after, first) >= heldBy(before, first) || heldBy(after, granted) <= 0 {
		c.set(caseShare, engineFail, "the checked engine's lease %s held %d bytes before and %d after; the second engine's lease %q holds %d",
			first, heldBy(before, first), heldBy(after, first), granted, heldBy(after, granted))
		return
	}
	where := ""
	if c.shared.evidence != "" {
		if err := keepShareEvidence(c.shared.evidence, before, after, freed, picture); err != nil {
			c.set(caseShare, engineIncomplete, "the records: %v", err)
			return
		}
		where = "; the records are in " + c.shared.evidence
	}
	c.set(caseShare, enginePass, "%s measured %s's lease %s at %d bytes before and %d after; %s asked for %d bytes, the broker asked modelhostd to yield and recorded the memory freed at %s, and %s drew a %d-byte picture under lease %s, measured at %d bytes%s",
		before.Instrument, c.manifest.Name, first, heldBy(before, first), heldBy(after, first), second.Name(), amount, freed.Time,
		second.Name(), len(picture), granted, heldBy(after, granted), where)
}

// diagnose writes one diagnostic line; the check goes on.
func (c *engineCheck) diagnose(err error) {
	//unchecked: a diagnostic line; the check goes on
	fmt.Fprintf(c.diagnostics, "engine check: %v\n", err)
}

// shareEngine installs and proves the second package in the check's scratch
// folder and returns its engine, not yet started.
func (c *engineCheck) shareEngine(ctx context.Context, pkg *modelhost.IPCPackage) (*modelhost.IPCEngine, error) {
	state := filepath.Join(c.scratch, "share")
	files := programfiles.NewVerifier(programfiles.Options{})
	tree, err := pkg.Install(ctx, files, pkg.InstallRoot(state), pkg.InstallRecord(state))
	if err != nil {
		return nil, err
	}
	temp := filepath.Join(state, "temp")
	if err := os.MkdirAll(temp, 0o700); err != nil {
		return nil, err
	}
	parts := map[string]modelhost.PartSource{}
	for role, path := range c.shared.parts {
		parts[role] = modelhost.PartSource{Path: path}
	}
	for _, role := range pkg.RequiredParts() {
		if _, ok := parts[role]; !ok {
			return nil, fmt.Errorf("%s needs its %s part: give --share-part", pkg.Name(), role)
		}
	}
	logger := slog.New(slog.NewTextHandler(c.diagnostics, nil))
	return modelhost.NewIPCEngine(modelhost.IPCEngineOptions{Package: pkg, Tree: tree, Files: files, Temp: temp,
		Logger: logger, Ready: modelhost.DefaultReady, Report: c.diagnose, Exited: engineproc.Report(logger, c.diagnostics, "engine check"),
		Watch: 30 * time.Second, Parts: parts, Options: c.shared.options})
}

// sharePicture draws one picture on the second engine over its own OA IPC
// connection and returns its bytes.
func (c *engineCheck) sharePicture(ctx context.Context, engine *modelhost.IPCEngine, model string) ([]byte, error) {
	connection, ok := engine.Client()
	if !ok {
		return nil, errors.New("the engine is not running")
	}
	results, reply, err := inferenceclient.NewImageWithTransport(connection).Generate(ctx, iwire.ImageRequest{Model: model,
		Mode: iwire.ImageModeGenerate, Prompt: "A red apple on a white table.", Size: "256x256", Count: 1,
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
	if err != nil {
		return nil, fmt.Errorf("image@1: %w", err)
	}
	if reply.Outcome != iwire.ReplyOutcomeCompleted || len(results) != 1 {
		return nil, fmt.Errorf("%s with %d pictures: %s", reply.Outcome, len(results), reply.Reason)
	}
	var picture bytesWriter
	if err := modelhostservice.ReadEngineMedia(ctx, connection, results[0].Delivery, &picture); err != nil {
		return nil, fmt.Errorf("content-reader@1: %w", err)
	}
	return picture, nil
}

// bytesWriter collects what is written to it.
type bytesWriter []byte

func (b *bytesWriter) Write(p []byte) (int, error) {
	*b = append(*b, p...)
	return len(p), nil
}

// freedRecord is the broker's resource.freed record of the yield, read
// through the runtime's own records: the record of the card between the two
// samples. Its private values, the programs, leases and bytes, reach only
// the person's own log viewer (logging LOG-P12); where they are present they
// must name lease yielding for granted.
func (c *engineCheck) freedRecord(ctx context.Context, lease, granted, from, to string) (logwire.Record, error) {
	if err := c.permitLogRead(c.self); err != nil {
		return logwire.Record{}, fmt.Errorf("the rule to read the runtime's records: %w", err)
	}
	reader, err := c.machine.ResolveLoggingReaderV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return logwire.Record{}, err
	}
	bound := reader.WithContext(ctx)
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: identity.NormalizeSubjectProgram(c.self)}
	records, err := readApplicationRecords(bound, bound, target)
	if err != nil {
		return logwire.Record{}, err
	}
	start, err1 := time.Parse(time.RFC3339Nano, from)
	end, err2 := time.Parse(time.RFC3339Nano, to)
	if err := errors.Join(err1, err2); err != nil {
		return logwire.Record{}, fmt.Errorf("the samples' times: %w", err)
	}
	for _, r := range records {
		at, err := time.Parse(time.RFC3339Nano, r.Time)
		if err != nil || r.Attrs["oa_event"] != "resource.freed" || r.Attrs["resource"] != c.resource || at.Before(start) || at.After(end) {
			continue
		}
		if held, ok := r.Attrs["lease.private"]; ok && (held != lease || r.Attrs["asker_lease.private"] != granted) {
			continue
		}
		return r, nil
	}
	return logwire.Record{}, fmt.Errorf("no resource.freed record of %s between %s and %s (%s)", c.resource, from, to, recordsSeen(records))
}

// keepShareEvidence writes the demo's records into folder: the card's
// holders before and after in the Panel's Device form, the broker's
// resource.freed record, and the picture.
func keepShareEvidence(folder string, before, after resourceclient.ResourceState, freed logwire.Record, picture []byte) error {
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	write := func(name string, value any) error {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(folder, name), append(data, '\n'), 0o600)
	}
	return errors.Join(write("before.json", deviceRecord(before)), write("after.json", deviceRecord(after)),
		write("freed.json", map[string]any{"time": freed.Time, "msg": freed.Msg, "attrs": freed.Attrs}),
		os.WriteFile(filepath.Join(folder, "picture.png"), picture, 0o600))
}

// deviceRecord is a resource state as the Panel's Device page shows it
// under Technical details.
func deviceRecord(s resourceclient.ResourceState) map[string]any {
	holders := make([]map[string]any, 0, len(s.Holders))
	for _, h := range s.Holders {
		holders = append(holders, map[string]any{"program": h.Program, "account": h.Account, "amount": h.Amount,
			"evidence": h.Evidence, "lease": h.Lease, "grant": h.Grant, "since": h.Since, "detail": h.Detail})
	}
	return map[string]any{"resource": s.Resource, "capacity": s.Capacity, "held": s.Held, "holders": holders,
		"observed": s.Observed, "instrument": s.Instrument}
}
