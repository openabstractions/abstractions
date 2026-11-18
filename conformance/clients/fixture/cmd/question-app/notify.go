package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
)

// notify posts one notification through the local runtime's
// abstraction.asks/notification@1 service as this app and prints the
// runtime's observation as one JSON line.
func notify() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	binding, err := facade.Discover().ResolveService(ctx, "abstraction.asks/notification@1", facade.Requirements{Scope: facade.ScopeLocal})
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
	q := asks.NotificationRequest{
		RequestRef: asks.RequestRef{Key: "question-fixture-" + hex.EncodeToString(raw), ReplayUntilMs: now.Add(time.Hour).UnixMilli()},
		Title:      "Check finished", Body: body, Tag: tag, Actions: []asks.NotificationAction{},
		ExpiresMs: now.Add(time.Hour).UnixMilli(), Delivery: asks.NotificationDeliveryNow,
	}
	out, err := asks.NewNotificationWithTransport(binding.Transport()).PostContext(ctx, q)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
