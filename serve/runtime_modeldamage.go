package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// A model whose plain file a load proved damaged (MarkPlainDamaged) is told
// to the person once per damage: a file OA downloaded is fetched again to
// a new file, and the damaged file stays until the new one is proven; a
// file OA did not download names what the person can do. Each damage told
// leaves a marker under the runtime's state, so a restart tells nothing
// again.

// damagedModel is one damaged plain copy the catalogue records.
type damagedModel struct {
	object string
	size   int64
	path   string
	// own is a file OA downloaded: no app reads it by path.
	own bool
	// key names this damage: the object, the path and the file's identity.
	key string
}

// damagedModels lists the damaged plain copies in the catalogue.
func damagedModels(c *modelpack.Catalogue) ([]damagedModel, error) {
	entries, err := c.Entries()
	if err != nil {
		return nil, err
	}
	var out []damagedModel
	for _, e := range entries {
		for _, r := range e.Representations {
			if r.Kind != modelpack.KindPlain || !r.Damaged {
				continue
			}
			sum := sha256.Sum256([]byte(e.Object + "\x00" + filepath.Clean(r.Path) + "\x00" + r.Identity))
			out = append(out, damagedModel{object: e.Object, size: e.Length, path: r.Path, own: !e.PathReaders, key: hex.EncodeToString(sum[:])})
		}
	}
	return out, nil
}

// damageNotice is the notification for d; refetching says OA downloads it
// again.
func damageNotice(d damagedModel, refetching bool) askwire.NotificationRequest {
	name := strings.TrimSuffix(filepath.Base(d.path), filepath.Ext(d.path))
	body := name + " is damaged on disk. Download it again or replace the file."
	if refetching {
		body = name + " was damaged on disk. OpenAbstractions is downloading it again."
	}
	until := time.Now().UnixMilli() + asks.MaxChoiceReplayMilliseconds
	ref := askwire.RequestRef{Key: "oa-model-damaged-" + d.key[:32], ReplayUntilMs: until}
	return askwire.NotificationRequest{RequestRef: ref, ExpiresMs: until, Title: "A model is damaged", Body: body, Tag: ref.Key,
		Delivery: askwire.NotificationDeliveryNow, Actions: []askwire.NotificationAction{}}
}

// modelDamage tells each damage once and starts a new download of OA's own.
type modelDamage struct {
	// told is the folder of markers of the damage already told.
	told string
	// notify posts a notification through the runtime's asks book.
	notify func(context.Context, askwire.NotificationRequest) error
	// refetch downloads object again to a new file; nil downloads nothing.
	refetch func(ctx context.Context, object string, size int64) error
	logf    func(string, ...any)
}

// pass tells every damage of c not told yet.
func (m *modelDamage) pass(ctx context.Context, c *modelpack.Catalogue) {
	if m == nil || c == nil || m.notify == nil {
		return
	}
	damaged, err := damagedModels(c)
	if err != nil {
		m.logf("runtime: model damage: the catalogue could not be read: %v", err)
		return
	}
	for _, d := range damaged {
		marker := filepath.Join(m.told, d.key)
		if _, err := os.Stat(marker); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			m.logf("runtime: model damage: %s: %v", marker, err)
			continue
		}
		refetching := false
		if d.own && m.refetch != nil {
			if err := m.refetch(ctx, d.object, d.size); err != nil {
				m.logf("runtime: model damage: %s is not downloaded again: %v", d.object, err)
			} else {
				refetching = true
			}
		}
		q := damageNotice(d, refetching)
		if !asks.ValidNotificationRequest(q) {
			m.logf("runtime: model damage: the notification of %s is invalid", d.object)
			continue
		}
		if err := m.notify(ctx, q); err != nil {
			m.logf("runtime: model damage: %s was not told: %v", d.object, err)
			continue
		}
		m.logf("runtime: model damage: %s at %s is damaged; told the person", d.object, d.path)
		if err := os.MkdirAll(m.told, 0o700); err == nil {
			err = os.WriteFile(marker, []byte(d.object+"\n"), 0o600)
		}
		if err != nil {
			m.logf("runtime: model damage: the marker of %s was not written: %v", d.object, err)
		}
	}
}

// askNotifier posts q from the runtime itself through its asks book.
func (a *runtimeAsks) askNotifier() func(context.Context, askwire.NotificationRequest) error {
	if a == nil || a.book == nil {
		return nil
	}
	return func(ctx context.Context, q askwire.NotificationRequest) error {
		program := a.rights.self().Program
		_, _, err := a.book.PostNotificationFrom(a.scope, program, q, listen.Seen{Why: "damaged model"}, asks.Publisher{},
			func() error { return a.notificationBlocked(ctx, program) })
		return err
	}
}
