package main

import (
	"math"
	"os"
	"strconv"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

const (
	launcherUnread         = "launcher_unread"
	launcherAccount        = "launcher_account"
	launcherConnector      = "launcher_connector"
	launcherForeignCode    = "launcher_foreign_code"
	launcherUnidentified   = "launcher_unidentified"
	launcherRefusalEvent   = "asks.launcher_refused"
	launcherRefusalMessage = "connector launcher refused"

	launcherSuppressionEvent   = "asks.launcher_refusal_suppressed"
	launcherSuppressionReason  = "launcher_rate_limit"
	launcherSuppressionMessage = "connector launcher refusal diagnostics suppressed"

	launcherRefusalHistory = 256
	launcherRefusalBurst   = 8
	launcherRefusalRefill  = 10 * time.Second
)

// The write budget uses elapsed time from this monotonic process clock.
var launcherRefusalEpoch = time.Now()

type launcherRefusalKey struct {
	pid    int
	birth  time.Time
	reason string
}

// launcherRefusalLog remembers the most recent distinct connector process
// and reason keys, including across reconnections. Its write budget covers
// both detail and aggregate records, including failed writes.
type launcherRefusalLog struct {
	mu sync.Mutex

	seen map[launcherRefusalKey]struct{}
	keys []launcherRefusalKey
	head int

	observedAt time.Duration
	refilledAt time.Duration
	tokens     int
	suppressed uint64
	noticed    bool
	noticedAt  time.Duration
}

func (r *launcherRefusalLog) reserve(key launcherRefusalKey, elapsed time.Duration, keep, burst int, refill time.Duration) (detail bool, suppressed uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[launcherRefusalKey]struct{}, keep)
		r.keys = make([]launcherRefusalKey, 0, keep)
		r.refilledAt, r.tokens = elapsed, burst
	}
	// A caller can sample the clock before another caller acquires the lock.
	elapsed = max(elapsed, r.observedAt)
	r.observedAt = elapsed
	steps := (elapsed - r.refilledAt) / refill
	if steps >= time.Duration(burst-r.tokens) {
		r.tokens, r.refilledAt = burst, elapsed
	} else {
		r.tokens += int(steps)
		r.refilledAt += steps * refill
	}

	// Any later refusal can drain a pending notice. The notice uses a
	// token and waits a full burst's refill time between attempts, leaving
	// refill opportunities available for new details.
	if r.suppressed != 0 && r.tokens > 0 && elapsed-r.noticedAt >= time.Duration(burst)*refill {
		suppressed = r.reserveNotice(elapsed)
	}
	if _, seen := r.seen[key]; seen {
		return false, suppressed
	}
	if len(r.keys) < keep {
		r.keys = append(r.keys, key)
	} else {
		delete(r.seen, r.keys[r.head])
		r.keys[r.head] = key
		r.head = (r.head + 1) % keep
	}
	r.seen[key] = struct{}{}
	// Reserve the last initial credit for the first suppression, even
	// when there is no later call to deliver a notice.
	if r.tokens == 0 || !r.noticed && r.tokens == 1 {
		if r.suppressed < math.MaxUint64 {
			r.suppressed++
		}
		if r.tokens == 1 {
			suppressed = r.reserveNotice(elapsed)
		}
		return false, suppressed
	}
	r.tokens--
	return true, suppressed
}

// reserveNotice spends one credit while the caller holds mu.
func (r *launcherRefusalLog) reserveNotice(elapsed time.Duration) uint64 {
	count := r.suppressed
	r.suppressed = 0
	r.noticed, r.noticedAt = true, elapsed
	r.tokens--
	return count
}

func (r *launcherRefusalLog) record(connector, launcher *identity.Peer, refusal string) {
	child, ok := launcherDiagnosticProcess(connector)
	if !ok {
		return
	}
	now := time.Now()
	key := launcherRefusalKey{pid: child.PID, birth: child.StartTime.UTC(), reason: refusal}
	detail, suppressed := r.reserve(key, now.Sub(launcherRefusalEpoch), launcherRefusalHistory, launcherRefusalBurst, launcherRefusalRefill)
	if suppressed != 0 {
		writeLauncherDiagnostic(now, launcherSuppressionMessage, map[string]string{
			"oa_event": launcherSuppressionEvent, "reason": launcherSuppressionReason, "count": strconv.FormatUint(suppressed, 10),
		})
	}
	if !detail {
		return
	}
	// Only the two kernel-derived process IDs and births are recorded. Native
	// image paths, the caller, and the question may contain private details.
	attrs := map[string]string{
		"oa_event": launcherRefusalEvent, "reason": refusal,
		"connector_pid": strconv.Itoa(child.PID), "connector_start": child.StartTime.UTC().Format(time.RFC3339Nano),
	}
	if parent, ok := launcherDiagnosticProcess(launcher); ok {
		attrs["launcher_pid"], attrs["launcher_start"] = strconv.Itoa(parent.PID), parent.StartTime.UTC().Format(time.RFC3339Nano)
	}
	writeLauncherDiagnostic(now, launcherRefusalMessage, attrs)
}

func writeLauncherDiagnostic(at time.Time, message string, attrs map[string]string) {
	runtimeRecordTo(os.Stderr, logstore.Record{
		Schema: logstore.SchemaVersion, Time: logstore.At(at), Level: logstore.LevelWarn,
		Msg: message, Attrs: attrs,
	}, "runtime: "+message)
}

func launcherDiagnosticProcess(peer *identity.Peer) (identity.Process, bool) {
	if peer == nil {
		return identity.Process{}, false
	}
	p, err := peer.Process.AtLeast(identity.ProofBound)
	return p, err == nil && !p.Recycled && p.PID > 0 && !p.StartTime.IsZero()
}
