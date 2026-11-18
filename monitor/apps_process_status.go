package main

import (
	"context"
	"log"
	"time"
)

func addAppsProcessStatus(ctx context.Context, account string, entries []appsRegistration) {
	var programs []string
	for _, entry := range entries {
		if entry.Application != nil && len(entry.Application.Instances) == 0 {
			programs = append(programs, entry.Program)
		}
	}
	if len(programs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	states, err := observeAppsProcesses(ctx, account, programs)
	unknown := 0
	for i := range entries {
		entry := &entries[i]
		if entry.Application == nil || len(entry.Application.Instances) != 0 {
			continue
		}
		switch running, known := states[entry.Program]; {
		case !known:
			entry.ProcessStatus = "unknown"
			unknown++
		case running:
			entry.ProcessStatus = "running"
		default:
			entry.ProcessStatus = "stopped"
		}
	}
	if err != nil {
		log.Printf("Apps process status unavailable: %v", err)
	} else if unknown != 0 {
		log.Printf("Apps process status unknown for %d registered programs", unknown)
	}
}
