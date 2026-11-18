package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity"
)

// applicationApprovalWakesFile holds the approval wakes of the last hour,
// apart from the message starts: an approval wake never takes a message
// start's place.
const applicationApprovalWakesFile = "approval-wakes.json"

// approvalWakesKept bounds the file when the person chose no hourly limit:
// the oldest wake is dropped and the new one is still offered.
const approvalWakesKept = 1024

const approvalWakesFileLimit = 512 << 10

// approvalWakeRow is one answering chat told of one approval: the
// answering subject, the asking chat (application and context) and the
// approval.
type approvalWakeRow struct {
	Account, Program, Asking, ID string
	At                           int64 `json:",omitempty"`
}

type approvalWakes struct {
	Wakes []approvalWakeRow
}

var errApprovalWakeOffered = errors.New("approval wake: already offered")

// reserveApprovalWake counts one approval wake, once per approval. The
// answering program's wakes in the hour stay within perHour, unless the
// person chose no limit, and one asking chat's approvals wake at most
// repeats times in the hour, unless repeats is 0.
func reserveApprovalWake(ctx context.Context, path string, wake approvalWakeRow, perHour, repeats int, now time.Time) bool {
	at := now.UnixMilli()
	hour := time.Hour.Milliseconds()
	err := cas.ChangeLimitContext(ctx, path, approvalWakesFileLimit, func(raw []byte) ([]byte, error) {
		var v approvalWakes
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &v); err != nil {
				// The file is OpenAbstractions' own; it starts again.
				log.Printf("asks: approval wakes file unreadable, starting again: %v", err)
				v = approvalWakes{}
			}
		}
		kept := v.Wakes[:0]
		program, asking := 0, 0
		for _, prior := range v.Wakes {
			// A backward clock keeps every potentially current row.
			if at >= prior.At && at-prior.At >= hour {
				continue
			}
			if prior.ID == wake.ID && prior.Account == wake.Account {
				return nil, errApprovalWakeOffered
			}
			kept = append(kept, prior)
			if prior.Account == wake.Account && identity.SameSubjectProgram(prior.Program, wake.Program) {
				program++
			}
			if prior.Account == wake.Account && prior.Asking == wake.Asking {
				asking++
			}
		}
		if perHour != messageStartNoLimit && program >= perHour {
			return nil, errors.New("approval wake: the answering app's hourly starts are used")
		}
		if repeats != 0 && asking >= repeats {
			return nil, errors.New("approval wake: the asking chat's repeats are used")
		}
		if len(kept) >= approvalWakesKept {
			kept = kept[len(kept)-approvalWakesKept+1:]
		}
		wake.At = at
		v.Wakes = append(kept, wake)
		return json.Marshal(v)
	})
	if errors.Is(err, errApprovalWakeOffered) {
		return true
	}
	if err != nil {
		log.Printf("asks: approval wake %s not offered: %v", wake.ID, err)
		return false
	}
	return true
}
