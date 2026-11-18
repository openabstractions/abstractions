package main

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestProviderRetirementReportsOverdueWithoutCompleting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, old, child, selectGeneration, release := heldRetiringProvider(t)
		report := make(chan error, 2)
		p.report = func(err error) {
			if strings.Contains(err.Error(), "tree exit still unconfirmed after") {
				report <- err
			}
		}
		name := old.file.Declaration.Name
		selectGeneration("overdue-successor")
		retired, closed := make(chan error, 1), make(chan error, 1)
		go func() { retired <- p.refreshProgramRegistrationsChecked() }()
		<-old.stop
		go func() { closed <- p.Close() }()
		synctest.Wait()
		<-time.After(providerForceTimeout)
		synctest.Wait()

		select {
		case <-report:
		default:
			t.Fatal("the stop budget passed without an overdue provider observation")
		}
		old.mu.Lock()
		childHeld := old.child == child
		old.mu.Unlock()
		p.mu.Lock()
		retirementHeld := p.retiring[name] == old
		p.mu.Unlock()
		if !childHeld || !retirementHeld || len(retired) != 0 || len(closed) != 0 || p.lookup(name) != nil {
			t.Fatal("expiry discarded the owned tree or completed retirement or Close")
		}
		release(nil)
		if err := errors.Join(<-retired, <-closed); err != nil {
			t.Fatal("the subsequent exact completion failed", err)
		}
		if child.stops.Load() != 1 || len(report) != 0 {
			t.Fatal("the joined owners requested or reported stop twice")
		}
	})
}
