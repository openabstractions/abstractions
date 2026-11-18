package main

import (
	"context"
	"testing"
	"time"
)

// The authenticated dial takes two fifths of its native caller's remaining
// deadline, never less than 2 s. The default 5 s call budget keeps 2 s.
func TestMessageDialBudgetDerivesFromTheNativeCaller(t *testing.T) {
	if got := messageDialBudget(context.Background()); got != messageDialDefault {
		t.Fatal("no caller deadline", got)
	}
	short, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got := messageDialBudget(short); got != messageDialDefault {
		t.Fatal("default call budget", got)
	}
	long, cancelLong := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancelLong()
	if got := messageDialBudget(long); got < 39*time.Second || got > 40*time.Second {
		t.Fatal("caller deadline", got)
	}
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if got := messageDialBudget(expired); got != messageDialDefault {
		t.Fatal("expired caller deadline", got)
	}
}

// One forward delivery observation takes half of its progress pass's
// remaining deadline, never less than 1 s. The 2 s background pass keeps 1 s.
func TestMessageForwardObserveBudgetDerivesFromTheProgressPass(t *testing.T) {
	if got := messageForwardObserveBudget(context.Background()); got != messageForwardObserveDefault {
		t.Fatal("no caller deadline", got)
	}
	pass, cancel := context.WithTimeout(context.Background(), messageProgressBudget)
	defer cancel()
	if got := messageForwardObserveBudget(pass); got != messageForwardObserveDefault {
		t.Fatal("background pass", got)
	}
	long, cancelLong := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancelLong()
	if got := messageForwardObserveBudget(long); got < 49*time.Second || got > 50*time.Second {
		t.Fatal("caller deadline", got)
	}
}
