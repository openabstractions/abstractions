package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"strconv"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-watch/go/cursor"
)

// ReadQuestionGrants reads the list an app's question showed, for the
// window's Details. It admits the bound Panel alone, as Connect does.
func (r *applicationsOperatorReceiver) ReadQuestionGrants(id, cursor string, limit int64) (applications.QuestionGrants, error) {
	forbidden := questionGrantsRefusal(applications.OutcomeForbidden, "caller")
	if r.call == nil {
		return forbidden, nil
	}
	d := r.host.directory
	c := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	peer, err := r.call.Peer()
	if c.Program == "" || identity.ValidBoxSubject(c.Program) || err != nil || d.connectPeer == nil {
		return forbidden, nil
	}
	if d.owner != c.Account || !d.connectPeer(r.ctx, peer) || r.call.Recheck() != nil {
		return forbidden, nil
	}
	return d.questionGrantsPage(r.ctx, id, cursor, limit), nil
}

func questionGrantsRefusal(outcome applications.Outcome, reason string) applications.QuestionGrants {
	return applications.QuestionGrants{Outcome: outcome, Lines: []applications.QuestionGrantLine{}, Reason: reason}
}

// questionGrantsPage answers one page of the list question id showed: as many
// whole lines as fit one reply, up to limit. The cursor binds the question
// and the list's digest, and names the first line left out.
func (d *applicationDirectory) questionGrantsPage(ctx context.Context, id, cursor string, limit int64) applications.QuestionGrants {
	if limit < 1 || limit > 128 {
		return questionGrantsRefusal(applications.OutcomeInvalid, "limit")
	}
	if d.questionRecord == nil {
		return questionGrantsRefusal(applications.OutcomeUnavailable, "asks")
	}
	record, found, err := d.questionRecord(id)
	if err != nil {
		return questionGrantsRefusal(applications.OutcomeUnavailable, "asks")
	}
	if !found || !asks.IsSelfRegistered(record.Key) {
		return questionGrantsRefusal(applications.OutcomeUnknown, "question")
	}
	var list []questionGrant
	digest := ""
	if record.Key == asks.SelfRegisteredKey {
		entry, ok := d.readQuestionGrants(id)
		if !ok {
			log.Printf("applications: question %s has no recorded list, so its Details show only its own lines", id)
			return questionGrantsRefusal(applications.OutcomeUnavailable, "list")
		}
		if list, err = d.questionListShown(record, entry); err != nil {
			log.Printf("applications: the list of question %s does not read, so its Details show only its own lines: %v", id, err)
			return questionGrantsRefusal(applications.OutcomeUnavailable, "list")
		}
		digest = entry.Digest
	}
	offset := 0
	if cursor != "" {
		var ok bool
		if offset, ok = readQuestionGrantsCursor(id, digest, cursor); !ok || offset >= len(list) {
			return questionGrantsRefusal(applications.OutcomeStale, "cursor")
		}
	}
	page := questionGrantsRefusal(applications.OutcomePage, "")
	for end := offset; end < len(list) && int64(end-offset) < limit; end++ {
		trial := page
		trial.Lines = append(append([]applications.QuestionGrantLine{}, page.Lines...), applications.QuestionGrantLine{Words: list[end].Words, Purpose: list[end].Purpose})
		trial.Cursor = ""
		if end+1 < len(list) {
			trial.Cursor = questionGrantsCursor(id, digest, end+1)
		}
		if !applicationV3ReplyFits(trial) {
			if end == offset {
				return questionGrantsRefusal(applications.OutcomeUnavailable, "bound:reply_bytes")
			}
			break
		}
		page = trial
	}
	if len(page.Lines) < len(list)-offset && page.Cursor == "" {
		page.Cursor = questionGrantsCursor(id, digest, offset+len(page.Lines))
	}
	return page
}

// questionGrantsCodec is <scope>.<offset>: the scope names the question and
// its list's digest.
var questionGrantsCodec = cursor.Codec{Separator: "."}

func questionGrantsScope(id, digest string) string {
	sum := sha256.Sum256([]byte("question-grants\x00" + id + "\x00" + digest))
	return hex.EncodeToString(sum[:])
}

func questionGrantsCursor(id, digest string, offset int) string {
	return questionGrantsCodec.Encode(cursor.Envelope{Epoch: questionGrantsScope(id, digest), Payload: strconv.Itoa(offset)})
}

func readQuestionGrantsCursor(id, digest, value string) (int, bool) {
	position, ok := questionGrantsCodec.Open(value, cursor.Envelope{Epoch: questionGrantsScope(id, digest)})
	offset, err := strconv.Atoi(position)
	if !ok || err != nil || offset <= 0 || value != questionGrantsCursor(id, digest, offset) {
		return 0, false
	}
	return offset, true
}
