package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A token-bound sidecar in the existing states directory retains first visible
// eligibility order. Existing message/state bytes stay readable by old binaries.
// Retained records acquire it lazily when first observed eligible. A recoverable
// reservation in the existing sequences directory publishes the prior item's
// state before another order can be reserved. Acceptance ID reservations and
// wall-clock milliseconds do not determine visibility order.
type messageWakeReservation struct {
	Key, Token, Binding string
	Order               uint64
}

type messageWakeOrder struct {
	Binding string
	Order   uint64
}

func (s *messageStore) wakeOrderPath(key, token string) string {
	return filepath.Join(s.dir, "states", key+"-"+token+"-wake.json")
}

func readMessageWakeOrder(raw []byte, binding string) (uint64, error) {
	if raw == nil {
		return 0, nil
	}
	var order messageWakeOrder
	if err := messageStoredJSON(raw, &order); err != nil {
		return 0, err
	}
	if order.Binding != binding || order.Order == 0 {
		return 0, errors.New("messages: invalid token-bound wake order")
	}
	return order.Order, nil
}

func messageWakeBinding(actor messageActor) string {
	return messageDigest(actor.Account + "\x00" + actor.Program + "\x00" + actor.Context)
}

func (s *messageStore) publishWakeOrder(ctx context.Context, binding string, pending messageWakeReservation) error {
	r, err := s.readRecord(ctx, pending.Key)
	if err != nil {
		return errors.New("messages: wake reservation lost canonical acceptance")
	}
	if r == nil || r.Token != pending.Token || r.ExpiresUnixMs <= s.now().UnixMilli() {
		// Expired acceptance can disappear during crash recovery. Its reserved
		// ordinal remains consumed; it never targets a replacement record.
		return nil
	}
	err = cas.ChangeLimitContext(ctx, s.wakeOrderPath(pending.Key, pending.Token), 1024, func(raw []byte) ([]byte, error) {
		current, err := s.readRecord(ctx, pending.Key)
		if err != nil {
			return nil, err
		}
		if current == nil || current.Token != pending.Token || current.ExpiresUnixMs <= s.now().UnixMilli() {
			return raw, nil
		}
		order, err := readMessageWakeOrder(raw, binding)
		if err != nil {
			return nil, err
		}
		if order != 0 && order != pending.Order {
			return nil, errors.New("messages: wake reservation conflicts")
		}
		return json.Marshal(messageWakeOrder{Binding: binding, Order: pending.Order})
	})
	if errors.Is(err, cas.ErrNoValue) {
		return nil
	}
	return err
}

func (s *messageStore) expireWakeOrder(ctx context.Context, key, token string) error {
	for _, path := range []string{s.wakeOrderPath(key, token), s.wakeShownPath(key, token)} {
		release, err := cas.LockContext(ctx, path, false)
		if err != nil {
			return err
		}
		err = os.Remove(path)
		release()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// A token-bound sidecar beside the wake order that earlier runtimes wrote when
// a body Wait answered this message's inbox owner with it. It stays readable
// and is no longer written: the chat's delivery record holds read state. A shown message projects
// no Page.wake for the 30-minute wake lease.
type messageWakeShown struct {
	Binding string
	At      int64
	Rewoken bool `json:",omitempty"`
}

const messageWakeShownLease = 30 * time.Minute

func (s *messageStore) wakeShownPath(key, token string) string {
	return filepath.Join(s.dir, "states", key+"-"+token+"-shown.json")
}

// handedToReceiver reports that a body Wait returned this acceptance to its
// receiving inbox's native owner: the chat's live page holds it as answered,
// or a shown mark an earlier runtime wrote says so. Expiry removes the mark
// after the terminal delivery.
func (s *messageStore) handedToReceiver(ctx context.Context, key, token string) bool {
	if r, err := s.readRecord(ctx, key); err == nil && r != nil && r.Token == token {
		if request, err := decodeRetainedMessageRequest(r.Spec); err == nil && s.answeredOnLivePage(ctx, r.Actor.Account, r.Receiver, request.Context, key, token) {
			return true
		}
	}
	raw, err := cas.ReadLimitContext(ctx, s.wakeShownPath(key, token), 1024)
	if err != nil || raw == nil {
		return false
	}
	var shown messageWakeShown
	return messageStoredJSON(raw, &shown) == nil && shown.Binding != "" && shown.At > 0
}

// wakeShown reports whether a shown mark suppresses this message's wake now.
// A missing, unreadable or foreign mark suppresses nothing.
func (s *messageStore) wakeShown(ctx context.Context, binding, key, token string) bool {
	raw, err := cas.ReadLimitContext(ctx, s.wakeShownPath(key, token), 1024)
	if err != nil || raw == nil {
		return false
	}
	var shown messageWakeShown
	if err := messageStoredJSON(raw, &shown); err != nil || shown.Binding != binding {
		return false
	}
	return shown.Rewoken || s.now().UnixMilli()-shown.At < messageWakeShownLease.Milliseconds()
}

func (s *messageStore) wakeForRecord(ctx context.Context, actor messageActor, key string, r *messageRecord) (string, error) {
	binding := messageWakeBinding(actor)
	// A record keeps its token-bound order once published. Every headers
	// read reads it without taking the store owner's lock; only a record
	// without an order reserves one under that lock.
	orderRaw, err := cas.ReadLimitContext(ctx, s.wakeOrderPath(key, r.Token), 1024)
	if err != nil {
		return "", err
	}
	storedOrder, err := readMessageWakeOrder(orderRaw, binding)
	if err != nil {
		return "", err
	}
	if storedOrder != 0 {
		return s.wakeKey(binding, storedOrder, key, r), nil
	}
	var reservation messageWakeReservation
	var order uint64
	err = s.changeOwner(ctx, func(head *messageStoreOwner) error {
		if head.Pending != nil {
			p := *head.Pending
			if !oasetup.AgentHex(p.Key, 32) || !oasetup.AgentHex(p.Token, 24) || !oasetup.AgentHex(p.Binding, 32) || p.Order == 0 || p.Order != *head.Next {
				return errors.New("messages: invalid pending wake order")
			}
			if err := s.publishWakeOrder(ctx, p.Binding, p); err != nil {
				return err
			}
			head.Pending = nil
		}
		orderRaw, err := cas.ReadLimitContext(ctx, s.wakeOrderPath(key, r.Token), 1024)
		if err != nil {
			return err
		}
		storedOrder, err := readMessageWakeOrder(orderRaw, binding)
		if err != nil {
			return err
		}
		if storedOrder != 0 {
			if storedOrder > *head.Next {
				return errors.New("messages: wake order exceeds durable sequence")
			}
			order = storedOrder
			return nil
		}
		if *head.Next == ^uint64(0) {
			return errors.New("messages: wake sequence exhausted")
		}
		*head.Next++
		reservation = messageWakeReservation{Key: key, Token: r.Token, Binding: binding, Order: *head.Next}
		head.Pending = &reservation
		order = *head.Next
		return nil
	})
	if err != nil {
		return "", err
	}
	if reservation.Order != 0 {
		if err := s.at("wake_order_reserved"); err != nil {
			return "", err
		}
		if err := s.publishWakeOrder(ctx, binding, reservation); err != nil {
			return "", err
		}
	}
	return s.wakeKey(binding, order, key, r), nil
}

func (s *messageStore) wakeKey(binding string, order uint64, key string, r *messageRecord) string {
	wake := fmt.Sprintf("%s-%020d", binding, order)
	s.indexWake(wake, messageWakeTarget{key: key, token: r.Token, expires: r.ExpiresUnixMs})
	return wake
}

// An outgoing undelivered report wakes its sender (architect ruling
// 2026-11-28, 2; MSG-NOTE-EXPIRES-UNREAD). The token-bound notice sidecar
// holds the chain the woken turn carries, written with the report, and the
// order the sender's binding got when its headers first projected the
// report. A notice is one woken hop: its chain is the original's Origin plus
// "notice:<message id>". An original whose chain reached the hop limit gives
// a quiet notice that projects no key. A person-started original gets one
// waking resend and one more notice; what that turn sends wakes nobody.
// Report acknowledgement and tombstone retention remove the sidecar.
type messageNoticeWake struct {
	Binding string   `json:",omitempty"`
	Order   uint64   `json:",omitempty"`
	Chain   []string `json:",omitempty"`
	Chained bool     `json:",omitempty"`
	Quiet   bool     `json:",omitempty"`
}

const messageNoticeLimit = 8192

func (s *messageStore) noticePath(key, token string) string {
	return filepath.Join(s.dir, "states", key+"-"+token+"-notice.json")
}

// messageReleaseNoticeSuffix names the side file that holds the wake order
// of a held send's release notice, apart from its delivery report's order.
const messageReleaseNoticeSuffix = "-released-notice.json"

// noticeOrderPath is the side file holding the wake order of one notice
// about a message: its release notice, or its delivery report.
func (s *messageStore) noticeOrderPath(ref messageEventRef) string {
	if ref.Change == messageReleaseChange(ref.Token) {
		return filepath.Join(s.dir, "states", ref.Key+"-"+ref.Token+messageReleaseNoticeSuffix)
	}
	return s.noticePath(ref.Key, ref.Token)
}

func readMessageNoticeWake(raw []byte) (messageNoticeWake, error) {
	var n messageNoticeWake
	if raw == nil {
		return n, nil
	}
	if err := messageStoredJSON(raw, &n); err != nil || n.Order != 0 && !oasetup.AgentHex(n.Binding, 32) || len(n.Chain) > messageWakeHopLimit+1 {
		return messageNoticeWake{}, errors.New("messages: invalid notice wake")
	}
	return n, nil
}

// recordNoticeChain keeps the notice's chain, read while the record is still
// whole. A notice without it wakes a turn that carries the hop-limit chain.
func (s *messageStore) recordNoticeChain(ctx context.Context, key, token string, r *messageRecord) error {
	err := cas.ChangeLimitContext(ctx, s.noticePath(key, token), messageNoticeLimit, func(raw []byte) ([]byte, error) {
		n, err := readMessageNoticeWake(raw)
		if err != nil || n.Chained {
			return raw, err
		}
		if !messageChainWakes(r) {
			n.Quiet, n.Chained = true, true
			return json.Marshal(n)
		}
		n.Chain, n.Chained = append(slices.Clone(r.Origin), "notice:"+r.ID), true
		return json.Marshal(n)
	})
	if errors.Is(err, cas.ErrNoValue) {
		return nil
	}
	return err
}

// wakeForNotice is the wake key a notice projects in its sender's binding.
// Its order comes once from the store owner's durable sequence, the one
// message keys use. A release notice and the delivery report of the same
// message each hold their own order; both carry the message's chain.
func (s *messageStore) wakeForNotice(ctx context.Context, actor messageActor, ref messageEventRef) (string, error) {
	binding := messageWakeBinding(actor)
	raw, err := cas.ReadLimitContext(ctx, s.noticePath(ref.Key, ref.Token), messageNoticeLimit)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	n, err := readMessageNoticeWake(raw)
	if err != nil {
		return "", err
	}
	if n.Quiet {
		return "", nil
	}
	orderPath := s.noticeOrderPath(ref)
	if orderPath != s.noticePath(ref.Key, ref.Token) {
		raw, err := cas.ReadLimitContext(ctx, orderPath, messageNoticeLimit)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		o, err := readMessageNoticeWake(raw)
		if err != nil {
			return "", err
		}
		n.Binding, n.Order = o.Binding, o.Order
	}
	if n.Order == 0 {
		// The ordinal is consumed in the owner file first; the sidecar then
		// takes it. An ordinal a failed sidecar write never used stays
		// harmless, and no sidecar can hold an order past the sequence.
		var order uint64
		err = s.changeOwner(ctx, func(head *messageStoreOwner) error {
			if head.Pending != nil {
				p := *head.Pending
				if !oasetup.AgentHex(p.Key, 32) || !oasetup.AgentHex(p.Token, 24) || !oasetup.AgentHex(p.Binding, 32) || p.Order == 0 || p.Order != *head.Next {
					return errors.New("messages: invalid pending wake order")
				}
				if err := s.publishWakeOrder(ctx, p.Binding, p); err != nil {
					return err
				}
				head.Pending = nil
			}
			if *head.Next == ^uint64(0) {
				return errors.New("messages: wake sequence exhausted")
			}
			*head.Next++
			order = *head.Next
			return nil
		})
		if err != nil {
			return "", err
		}
		err = cas.ChangeLimitContext(ctx, orderPath, messageNoticeLimit, func(raw []byte) ([]byte, error) {
			current, err := readMessageNoticeWake(raw)
			if err != nil {
				return nil, err
			}
			if current.Order == 0 {
				current.Binding, current.Order = binding, order
			}
			n.Binding, n.Order = current.Binding, current.Order
			return json.Marshal(current)
		})
		if err != nil {
			return "", err
		}
	}
	if n.Binding != binding {
		return "", nil // Another inbox's report projects nothing here.
	}
	wake := fmt.Sprintf("%s-%020d", binding, n.Order)
	s.indexWake(wake, messageWakeTarget{key: ref.Key, token: ref.Token, expires: math.MaxInt64, notice: true, chain: n.Chain, chained: n.Chained})
	return wake, nil
}

func (s *messageStore) removeNotice(ctx context.Context, key, token string) error {
	return s.removeNoticeFile(ctx, s.noticePath(key, token))
}

func (s *messageStore) removeNoticeFile(ctx context.Context, path string) error {
	release, err := cas.LockContext(ctx, path, false)
	if err != nil {
		return err
	}
	err = os.Remove(path)
	release()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// noticeOnLivePage reports a report the inbox's live body page holds: its
// owner read it on that page and no further wake is due.
func (s *messageStore) noticeOnLivePage(ctx context.Context, actor messageActor, ref messageEventRef) bool {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(actor.Account, actor.Program, actor.Context), messageDeliveryLimit)
	if err != nil || raw == nil {
		return false
	}
	d, err := readMessageDelivery(raw)
	if err != nil {
		return false
	}
	for _, p := range d.Pointers {
		if p.Key == ref.Key && p.Token == ref.Token && p.DeliveryReport == ref.DeliveryReport {
			return true
		}
	}
	return false
}

// messageWakeKey is the wake key of this message in its receiving chat's
// inbox, as that chat's headers project it. The launcher reserves its pointer
// under this key in the existing wake ledger, one key per new message.
func (h *applicationsHost) messageWakeKey(ctx context.Context, key string, r *messageRecord, request *msg.SendRequest) (string, error) {
	return h.messages.wakeForRecord(ctx, messageStateReceiver(r, request), key, r)
}
