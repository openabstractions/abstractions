package main

import (
	"context"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// applicationsObserver gives the generated applications client the
// context-per-call shape that appservice.RegisteredApplicationProgram reads.
type applicationsObserver struct{ client *wire.ApplicationsClient }

func (d applicationsObserver) Observe(ctx context.Context, cursor string, waitMS int64) (wire.ApplicationPage, error) {
	return d.client.WithContext(ctx).Observe(cursor, waitMS)
}
