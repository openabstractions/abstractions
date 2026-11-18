package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
)

func TestNotificationShowFailureReportsOnceAndStillRetries(t *testing.T) {
	for _, tt := range []struct {
		name    string
		surface notificationSurface
		outcome string
	}{
		{"absent", nil, "Native notifications are unavailable"},
		{"disabled", &failingToastSurface{err: errNotificationSurfaceDisabled}, "Native notifications are turned off"},
		{"show error", &failingToastSurface{err: errors.New("SECRET_POST_ERROR")}, "The native notification could not be shown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logged bytes.Buffer
			saved := log.Writer()
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(saved) })
			now := time.Now()
			path := filepath.Join(t.TempDir(), "activity.json")
			p := newNotificationPresenter(context.Background(), tt.surface)
			p.showActivity.path = path
			record := postedRecord(t, "SECRET_RECORD_ID", "SECRET_PRESENTATION_TOKEN", now)
			record.Request.Title, record.Request.Body = "SECRET_TITLE", "SECRET_BODY"
			page := asksapi.NotificationChangePage{Records: []asksapi.NotificationRecord{record}}
			p.apply(page, true, false, nil)
			if len(p.showActivity.lines()) != 0 || logged.Len() != 0 {
				t.Fatal("a locked session did not attempt to show the notice")
			}
			p.resync(true, nil)
			p.resync(true, nil)
			restarted := newNotificationPresenter(context.Background(), tt.surface)
			restarted.showActivity.path = path
			restarted.apply(page, true, true, nil)
			lines := restarted.showActivity.lines()
			if len(lines) != 1 || lines[0].What != "Notification" || lines[0].Outcome != tt.outcome {
				t.Fatal(lines)
			}
			if strings.Count(logged.String(), tt.outcome) != 1 || strings.Contains(logged.String(), "SECRET_") {
				t.Fatalf("expected one safe diagnostic: %q", logged.String())
			}
			r := panelRequest(t, (&servicePanel{appActivity: restarted.showActivity}).handler("test-key"), "/activity/app-requests", nil)
			view := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
			if len(view.Events) != 1 || view.Events[0].Result != tt.outcome || strings.Contains(r.Body.String(), "SECRET_") {
				t.Fatalf("expected one safe Activity row: %s", r.Body.String())
			}
			surface := &fakeToastSurface{}
			p.surface = surface
			p.resync(true, nil)
			p.resync(true, nil)
			if len(surface.shown) != 1 || surface.shown[0].Token != record.Presentation {
				t.Fatal("successful retry lost or duplicated the original notice")
			}
		})
	}
}

type failingToastSurface struct{ err error }

func (s *failingToastSurface) Show(shownNotification) error { return s.err }
func (s *failingToastSurface) Remove(string, string) error  { return nil }

func TestNotificationActivityRetriesAfterNativeShowRecovers(t *testing.T) {
	var logged bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(saved) })
	now := time.Now()
	root := t.TempDir()
	blocker := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	p := newNotificationPresenter(t.Context(), &failingToastSurface{err: errors.New("SECRET_NATIVE_ERROR")})
	p.now = func() time.Time { return now }
	p.showActivity.path = filepath.Join(blocker, "activity.json")
	record := postedRecord(t, "a1", "t1", now)
	page := asksapi.NotificationChangePage{Records: []asksapi.NotificationRecord{record}}
	p.apply(page, true, true, nil)
	p.resync(true, nil)
	if strings.Count(logged.String(), "could not be shown") != 1 || !strings.Contains(logged.String(), "Activity entry is pending") {
		t.Fatal(logged.String())
	}
	p.showActivity.path = filepath.Join(root, "activity.json")
	p.surface = &fakeToastSurface{}
	now = now.Add(trayCallBudget)
	p.resync(true, nil)
	if lines := p.showActivity.lines(); len(lines) != 1 || lines[0].Outcome != "The native notification could not be shown" ||
		strings.Count(logged.String(), "could not be shown") != 1 || strings.Contains(logged.String(), "SECRET_") {
		t.Fatal(lines, logged.String())
	}
}

func TestPresenterActivityWriteWakesOpenPanel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), trayCallBudget)
	defer cancel()
	path := filepath.Join(t.TempDir(), "application-activity.json")
	source := appRequestsActivitySource(applicationActivityLog{path: path})
	first := source.observe(ctx, "", 0)
	answers := make(chan activityAnswer, 1)
	go func() { answers <- source.observe(ctx, first.next, trayCallBudget) }()
	line, err := json.Marshal([]applicationActivity{{App: "OpenAbstractions", What: "Notification", Outcome: "Native notifications are turned off"}})
	if err != nil {
		t.Fatal(err)
	}
	// The separate presenter writes the same owned file. Its process-local
	// panelChanges signal is not available to the Panel.
	if err := cas.ReplaceLimit(path, applicationActivityBytes, line); err != nil {
		t.Fatal(err)
	}
	select {
	case answer := <-answers:
		if answer.next == first.next || len(answer.changed) != 1 || answer.changed[0] != "app-requests" {
			t.Fatalf("the Activity cursor did not see the other process: %+v", answer)
		}
	case <-ctx.Done():
		t.Fatal("the open Activity page did not see the presenter write")
	}
}
