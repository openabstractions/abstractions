package agentconn

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

// starterContext is the context of a setup command. The command has no clock of
// its own: it runs until its starter ends it, by an interrupt or by stopping
// its process tree.
func starterContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// setupHelper names the agent helper a setup command writes into the agent's
// settings. The helper is opened for its identity and never started.
type setupHelper struct{ program, key string }

func (h *setupHelper) flags(flags *flag.FlagSet) {
	flags.StringVar(&h.program, "helper-program", "", "absolute helper to save in the agent's settings, opened only for identity; default is this program")
	flags.StringVar(&h.key, "helper-key", "", "file identity of --helper-program")
}

// valid reports a helper named with both its path and its file identity, or
// no helper at all.
func (h setupHelper) valid() bool {
	return h == setupHelper{} || filepath.IsAbs(h.program) && h.key != ""
}

// resolve is the program to save: the named helper while it is still the
// file the caller holds, or this program when the caller named none.
func (h setupHelper) resolve(ctx context.Context) (string, error) {
	if h.program == "" {
		return os.Executable()
	}
	image, _, err := setupIdentity(ctx, h.program, false)
	if err != nil {
		return "", refuseSetup("helper", "helper identity unavailable")
	}
	if image.FileID().Key() != h.key {
		return "", errors.Join(refuseSetup("helper", "helper changed since it was selected"), image.Close())
	}
	return h.program, image.Close()
}

// setupRefusal is a setup failure with its closed reason. The Panel reads
// the reason from the OA_AGENT_SETUP_ERROR line and words it for the person.
type setupRefusal struct{ reason, text string }

func (r *setupRefusal) Error() string { return r.text }

// refuseSetup is a setup failure the Panel words from reason.
func refuseSetup(reason, text string) error { return &setupRefusal{reason, text} }

// setupReason is err's closed reason, "other" for a failure without one.
func setupReason(ctx context.Context, err error) string {
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return "deadline"
	}
	var refusal *setupRefusal
	if errors.As(err, &refusal) {
		return refusal.reason
	}
	return "other"
}
