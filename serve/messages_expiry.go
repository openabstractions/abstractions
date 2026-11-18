package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// This index owns expiry work for canonical records and fresh-key aliases.
// Each head/page is bounded independently of retained history. Operations
// append one reference. The expiry worker reads the published chain in bounded
// slices off the serving path and uses its expiry times to schedule cleanup.
const messageExpiryPageEntries = 128
const messageExpiryWork = 64

type messageExpiryHead struct {
	Profile, First, Last, Page string
	Offset                     int
}
type messageExpiryPage struct {
	Profile, Next string
	Entries       []messagePointer
}

func (s *messageStore) expiryPagePath(token string) string {
	return filepath.Join(s.dir, "expiry", token+".json")
}

func (s *messageStore) expiryHeadPath() string { return filepath.Join(s.dir, "expiry", "head.json") }

func readMessageExpiryHead(raw []byte) (messageExpiryHead, error) {
	h := messageExpiryHead{Profile: "messages-expiry-head@1"}
	if raw == nil {
		return h, nil
	}
	if err := messageStoredJSON(raw, &h); err != nil || h.Profile != "messages-expiry-head@1" || h.Offset < 0 || h.Offset > messageExpiryPageEntries {
		return h, errors.New("messages: invalid expiry head")
	}
	for _, token := range []string{h.First, h.Last, h.Page} {
		if token != "" && !oasetup.AgentHex(token, 24) {
			return h, errors.New("messages: invalid expiry page identity")
		}
	}
	return h, nil
}
func readMessageExpiryPage(raw []byte) (messageExpiryPage, error) {
	p := messageExpiryPage{Profile: "messages-expiry-page@1", Entries: []messagePointer{}}
	if raw == nil {
		return p, nil
	}
	if err := messageStoredJSON(raw, &p); err != nil || p.Profile != "messages-expiry-page@1" || p.Entries == nil || len(p.Entries) > messageExpiryPageEntries || p.Next != "" && !oasetup.AgentHex(p.Next, 24) {
		return p, errors.New("messages: invalid expiry page")
	}
	for _, ref := range p.Entries {
		if !oasetup.AgentHex(ref.Key, 32) || ref.Token == "" || ref.ExpiresUnixMs <= 0 {
			return p, errors.New("messages: invalid expiry reference")
		}
	}
	return p, nil
}

func (s *messageStore) appendExpiry(ctx context.Context, ref messagePointer) error {
	completed := false
	err := cas.ChangeLimitContext(ctx, s.expiryHeadPath(), 4096, func(raw []byte) ([]byte, error) {
		h, err := readMessageExpiryHead(raw)
		if err != nil {
			return nil, err
		}
		if h.Last != "" {
			linked := ""
			appended := false
			err = cas.ChangeLimitContext(ctx, s.expiryPagePath(h.Last), 128<<10, func(raw []byte) ([]byte, error) {
				if raw == nil {
					return nil, errors.New("messages: referenced expiry tail missing")
				}
				p, err := readMessageExpiryPage(raw)
				if err != nil {
					return nil, err
				}
				if s.inspect != nil {
					s.inspect("expiry_page_entries", len(p.Entries))
				}
				if p.Next != "" {
					linked = p.Next
					return raw, nil
				}
				for _, existing := range p.Entries {
					if existing.Key == ref.Key && existing.Token == ref.Token {
						appended = true
						return raw, nil
					}
				}
				if len(p.Entries) < messageExpiryPageEntries {
					p.Entries = append(p.Entries, ref)
					appended = true
					return json.Marshal(p)
				}
				token, err := applicationToken()
				if err != nil {
					return nil, err
				}
				newPage := messageExpiryPage{Profile: "messages-expiry-page@1", Entries: []messagePointer{ref}}
				if err = cas.ChangeLimitContext(ctx, s.expiryPagePath(token), 128<<10, func(current []byte) ([]byte, error) {
					if current != nil {
						return nil, errors.New("messages: expiry identity collision")
					}
					return json.Marshal(newPage)
				}); err != nil {
					return nil, err
				}
				p.Next, linked, appended = token, token, true
				return json.Marshal(p)
			})
			if err != nil {
				return nil, err
			}
			if linked != "" {
				h.Last = linked
			}
			if !appended {
				// One crashed link is repaired per call. The pending acceptance
				// remains discoverable; no canonical record is published here.
				return json.Marshal(h)
			}
			completed = true
			return json.Marshal(h)
		}
		token, err := applicationToken()
		if err != nil {
			return nil, err
		}
		p := messageExpiryPage{Profile: "messages-expiry-page@1", Entries: []messagePointer{ref}}
		if err = cas.ChangeLimitContext(ctx, s.expiryPagePath(token), 128<<10, func(current []byte) ([]byte, error) {
			if current != nil {
				return nil, errors.New("messages: expiry identity collision")
			}
			return json.Marshal(p)
		}); err != nil {
			return nil, err
		}
		h.First, h.Last, h.Page = token, token, token
		completed = true
		return json.Marshal(h)
	})
	if err == nil && !completed {
		return errors.New("messages: expiry link repair pending")
	}
	return err
}

// Expiry is checked separately before every disclosure. A due item keeps its
// page unsettled until the exact record and its effects have settled.
// reportOnly says the record waits for nothing but the publication of its
// terminal delivery report.
func (s *messageStore) expireScheduledRecord(ctx context.Context, ref messagePointer) (settled, reportOnly bool, err error) {
	if err := s.expireRecord(ctx, ref); err != nil {
		return false, false, err
	}
	// A finishing Post releases its owner after retaining any failure.
	if s.waitingNoticePosting(ref.Key, ref.Token) {
		return false, false, nil
	}
	record, err := s.readRecord(ctx, ref.Key)
	if err != nil {
		return false, false, err
	}
	if record == nil || record.Token != ref.Token {
		return true, false, nil
	}
	rest := (record.Forward == nil || record.Alias || record.Delivery != nil) &&
		(record.Audit == nil || record.AuditDone) &&
		!messageStartAuditPending(record.Audit, record.Start) && !waitingNoticeFailurePending(record)
	reported := record.Delivery == nil || record.Delivery.Reported
	return rest && reported, rest && !reported, nil
}

func (s *messageStore) markExpiryEntry(ctx context.Context, item messageExpiryItem) (bool, error) {
	allDone := false
	err := cas.ChangeLimitContext(ctx, s.expiryPagePath(item.page), 128<<10, func(raw []byte) ([]byte, error) {
		if raw == nil {
			return nil, os.ErrNotExist
		}
		page, err := readMessageExpiryPage(raw)
		if err != nil {
			return nil, err
		}
		if item.offset >= len(page.Entries) {
			return nil, errors.New("messages: expiry entry missing")
		}
		ref := &page.Entries[item.offset]
		if expiryIdentity(*ref) != item.id || ref.ExpiresUnixMs != item.expires {
			return nil, errors.New("messages: expiry entry changed")
		}
		wasExpired := ref.Expired
		ref.Expired = true
		allDone = expiryPageSettled(page)
		if wasExpired {
			return raw, nil
		}
		return json.Marshal(page)
	})
	return allDone, err
}

func expiryPageSettled(page messageExpiryPage) bool {
	for _, ref := range page.Entries {
		if !ref.Expired {
			return false
		}
	}
	return true
}

// Prune the oldest settled page. Keep the legacy head cursor readable and
// leave a torn tail link for the existing append repair. Daily retention owns
// the actual file removal under RUN-R12.
func (s *messageStore) pruneExpiryHead(ctx context.Context) (string, bool, error) {
	var removed string
	var empty bool
	err := cas.ChangeLimitContext(ctx, s.expiryHeadPath(), 4096, func(raw []byte) ([]byte, error) {
		h, err := readMessageExpiryHead(raw)
		if err != nil || h.First == "" {
			return raw, err
		}
		data, err := cas.ReadLimitContext(ctx, s.expiryPagePath(h.First), 128<<10)
		if err != nil {
			return nil, err
		}
		if data == nil {
			return nil, os.ErrNotExist
		}
		page, err := readMessageExpiryPage(data)
		if err != nil {
			return nil, err
		}
		if !expiryPageSettled(page) || (h.Last == h.First) != (page.Next == "") {
			return raw, nil
		}
		removed, h.First = h.First, page.Next
		if h.Page == removed {
			h.Page, h.Offset = h.First, 0
		}
		empty = h.First == ""
		if empty {
			h.Last, h.Page, h.Offset = "", "", 0
		}
		return json.Marshal(h)
	})
	return removed, empty, err
}
