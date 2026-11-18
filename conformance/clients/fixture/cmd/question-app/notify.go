package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
)

// notify posts one notification through the local runtime's
// abstraction.asks/notification@1 service as this app and prints the
// runtime's observation as one JSON line.
func notify() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	notifications, err := facade.Discover().ResolveAsksNotification(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	now := time.Now()
	body := "Question Fixture finished its check."
	tag := "question-fixture"
	q := asksapi.NotificationRequest{
		RequestRef: asksapi.RequestRef{Key: "question-fixture-" + hex.EncodeToString(raw), ReplayUntilMs: now.Add(time.Hour).UnixMilli()},
		Title:      "Check finished", Body: body, Tag: tag, Actions: []asksapi.NotificationAction{},
		ExpiresMs: now.Add(time.Hour).UnixMilli(), Delivery: asksapi.NotificationDeliveryNow,
	}
	out, err := notifications.WithContext(ctx).Post(q)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
