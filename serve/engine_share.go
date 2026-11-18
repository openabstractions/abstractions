package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	resourceclient "github.com/openabstractions/abstraction-resource/go/client"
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
// checked package's engine holds the card under modelhostd's lease. The
// modelhostd beside this command then hosts the second package's engine
// under a second lease, through the holder every OA provider uses, and asks for more than is free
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
	second, err := modelhost.ReadEnginePackage(c.shared.dir)
	if err != nil {
		c.set(caseShare, engineFail, "the second package: %v", err)
		return
	}
	if !slices.Contains(second.Serves, imageContract) {
		c.set(caseShare, engineIncomplete, "the second package %s serves no %s", second.Name, imageContract)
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
	drawn, err := c.startShareEngine(ctx, amount)
	if err != nil {
		var incomplete shareIncomplete
		if errors.As(err, &incomplete) {
			c.set(caseShare, engineIncomplete, "%v", err)
		} else {
			c.set(caseShare, engineFail, "%s asked for %d bytes of %s beside the checked engine's %d: %v", second.Name, amount, c.resource, heldBy(before, first), err)
		}
		return
	}
	defer drawn.release(c.diagnose)
	picture := drawn.picture
	after, err := table.HoldersContext(ctx, c.resource, true)
	if err != nil {
		c.set(caseShare, engineIncomplete, "the resource table: %v", err)
		return
	}
	granted := ""
	for _, row := range after.Holders {
		if row.Evidence == resourceclient.EvidenceClaimed && row.Lease != "" && row.Lease != first && identity.SameSubjectProgram(row.Program, c.modelhost) {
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
		before.Instrument, c.manifest.Name, first, heldBy(before, first), heldBy(after, first), second.Name, amount, freed.Time,
		second.Name, len(picture), granted, heldBy(after, granted), where)
}

// diagnose writes one diagnostic line; the check goes on.
func (c *engineCheck) diagnose(err error) {
	//unchecked: a diagnostic line; the check goes on
	fmt.Fprintf(c.diagnostics, "engine check: %v\n", err)
}

// shareIncomplete is a share case modelhostd could not run.
type shareIncomplete struct{ error }

// sharedDrawing is the second engine modelhostd hosts under its own lease
// on the check's runtime, after its picture.
type sharedDrawing struct {
	picture []byte
	release func(report func(error))
}

// startShareEngine has the modelhostd beside this command host the second
// package's engine against the check's runtime: it installs the package in
// the scratch folder, leases amount bytes of the checked resource, draws one
// picture and holds its lease until release.
func (c *engineCheck) startShareEngine(ctx context.Context, amount int64) (*sharedDrawing, error) {
	state := filepath.Join(c.scratch, "share")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return nil, shareIncomplete{err}
	}
	picturePath := filepath.Join(state, "picture.png")
	process, err := c.runtime.instance()
	if err != nil {
		return nil, shareIncomplete{fmt.Errorf("the check's runtime: %w", err)}
	}
	args := []string{"check-share", "--runtime", c.runtime.endpoint, "--runtime-program", c.self, "--runtime-pid", strconv.Itoa(process.PID)}
	if process.Generation != 0 {
		args = append(args, "--runtime-generation", strconv.FormatUint(uint64(process.Generation), 10))
	} else {
		args = append(args, "--runtime-started", process.StartTime.Format(time.RFC3339Nano))
	}
	args = append(args, "--package", c.shared.dir,
		"--state", state, "--resource", c.resource, "--amount", strconv.FormatInt(amount, 10), "--picture", picturePath)
	for _, role := range slices.Sorted(maps.Keys(c.shared.parts)) {
		args = append(args, "--part", role+"="+c.shared.parts[role])
	}
	for _, name := range slices.Sorted(maps.Keys(c.shared.options)) {
		args = append(args, "--option", name+"="+c.shared.options[name])
	}
	cmd := childproc.Hidden(exec.CommandContext(ctx, c.modelhost, args...))
	var stderr strings.Builder
	last := &lastLines{into: &stderr}
	cmd.Stderr = io.MultiWriter(c.diagnostics, last)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, shareIncomplete{err}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, shareIncomplete{err}
	}
	if err := cmd.Start(); err != nil {
		return nil, shareIncomplete{fmt.Errorf("starting %s: %w", c.modelhost, err)}
	}
	line, readErr := bufio.NewReader(stdout).ReadString('\n')
	if readErr != nil || !strings.HasPrefix(line, "drawn ") {
		//unchecked: the exit status below carries the outcome
		_ = stdin.Close()
		waitErr := cmd.Wait()
		why := strings.TrimSpace(stderr.String())
		if why == "" {
			why = fmt.Sprint(errors.Join(readErr, waitErr))
		}
		var exit *exec.ExitError
		if errors.As(waitErr, &exit) && exit.ExitCode() == 2 && last.olderModelhost {
			return nil, shareIncomplete{fmt.Errorf("%s is older than this command and has no share case; update OpenAbstractions to run it", c.modelhost)}
		}
		if errors.As(waitErr, &exit) && exit.ExitCode() == 3 {
			return nil, shareIncomplete{errors.New(why)}
		}
		return nil, errors.New(why)
	}
	picture, err := os.ReadFile(picturePath)
	release := func(report func(error)) {
		//unchecked: closing standard input asks modelhostd to release its lease
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			report(fmt.Errorf("modelhostd check-share: %w", err))
		}
	}
	if err != nil {
		release(c.diagnose)
		return nil, fmt.Errorf("the second engine's picture: %w", err)
	}
	return &sharedDrawing{picture: picture, release: release}, nil
}

// lastLines keeps the last line written through it, and notes a modelhostd
// that does not know the check-share command.
type lastLines struct {
	into           *strings.Builder
	olderModelhost bool
}

func (l *lastLines) Write(p []byte) (int, error) {
	if strings.Contains(string(p), `unknown command "check-share"`) {
		l.olderModelhost = true
	}
	if text := strings.TrimSpace(string(p)); text != "" {
		lines := strings.Split(text, "\n")
		l.into.Reset()
		l.into.WriteString(lines[len(lines)-1])
	}
	return len(p), nil
}

// freedRecord is the broker's resource.freed record of the yield, read
// through the runtime's own records: the record of the card between the two
// samples. Its private values, the programs, leases and bytes, reach only
// the person's own log viewer (logging LOG-P12); where they are present they
// must name lease yielding for granted.
func (c *engineCheck) freedRecord(ctx context.Context, lease, granted, from, to string) (logwire.Record, error) {
	reader, err := c.machine.ResolveLoggingReaderV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return logwire.Record{}, err
	}
	bound := reader.WithContext(ctx)
	records, err := readApplicationRecords(bound, bound, c.modelhostTarget())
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
