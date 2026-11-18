package main

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// reconcileSetupPictureEngine reads the picture registrations once at
// Presenter start and records any blocked state in one log line.
func reconcileSetupPictureEngine(lifetime context.Context) {
	journal, err := setup.DefaultJournal()
	if err != nil {
		log.Printf("picture engine: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(lifetime, 30*time.Second)
	defer cancel()
	if err := setup.ReconcilePictureEngine(ctx, journal); err != nil && lifetime.Err() == nil {
		log.Printf("picture engine: %s", strings.ReplaceAll(err.Error(), "\n", ", "))
	}
}
