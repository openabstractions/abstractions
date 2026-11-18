package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"

	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/models"
	router "github.com/openabstractions/abstraction-router/go"
)

// modelsContract is the service a native server lists among its services
// when it states its own current models.
const modelsContract = "abstraction.inference/models@1"

// liveModels reports whether d's server states its own current models.
func (d providerDeclaration) liveModels() bool {
	return slices.Contains(d.Contracts, modelsContract)
}

// liveModelPage is the page size the runtime asks a server for.
const liveModelPage = 256

// readLiveModels reads a native server's whole current list over transport,
// a page at a time, up to one entry past the router's bound so the router
// sees and logs the cut. A list that changes while it is read starts over
// once.
func readLiveModels(ctx context.Context, transport listen.FrameClient) ([]router.ServedModel, error) {
	return readModelPages(models.NewModelsClient(transport.WithContext(ctx)).List)
}

// readModelPages reads a whole list through list. A page that continues the
// list must carry a model, so the read ends within the router's bound.
func readModelPages(list func(cursor string, limit int64) (models.ModelList, error)) ([]router.ServedModel, error) {
	for attempt := 0; attempt < 2; attempt++ {
		var out []router.ServedModel
		cursor, version := "", ""
		for {
			page, err := list(cursor, liveModelPage)
			if err != nil {
				return nil, err
			}
			if page.Outcome == models.ModelListOutcomeGap {
				break
			}
			if page.Outcome != models.ModelListOutcomeListed {
				return nil, fmt.Errorf("models@1 list: %s %s", page.Outcome, page.Reason)
			}
			if version == "" {
				version = page.Version
			} else if page.Version != version {
				break
			}
			for _, m := range page.Models {
				out = append(out, router.ServedModel{Modality: m.Modality, Model: m.Model})
			}
			if page.Next == "" || len(out) > liveModelBound {
				return out, nil
			}
			if len(page.Models) == 0 {
				return nil, errors.New("models@1 list: a page with no models continues the list")
			}
			cursor = page.Next
		}
	}
	return nil, errors.New("models@1 list: the list kept changing while it was read")
}

// liveModelBound is the router's per-server bound; the reader stops past it.
const liveModelBound = 1024

// readingKey names s's kept reading: its provider name and program, which
// stay the same across restarts and router host rebuilds.
func (s *providerSupervisor) readingKey() string {
	return s.file.Declaration.Name + "\x00" + s.file.Declaration.Program
}

// liveReadingsFile holds the last models@1 reading of each live-models
// provider, by name and program, so an on-demand provider stays routable across
// restarts without being started to list it.
const liveReadingsFile = "provider-live-models.json"

// liveReadingsLimit bounds the readings file.
const liveReadingsLimit = 4 << 20

// liveReadings is the kept last reading per provider binding. Reading and
// writing fail open: a missing or unreadable file reads as no readings and
// a failed write is reported.
type liveReadings struct {
	path   string
	report func(error)
	mu     sync.Mutex
	loaded bool
	byHost map[string][]router.ServedModel
}

func (l *liveReadings) loadLocked() {
	if l.loaded {
		return
	}
	l.loaded, l.byHost = true, map[string][]router.ServedModel{}
	raw, err := cas.ReadLimit(l.path, liveReadingsLimit)
	if err != nil || raw == nil {
		if err != nil {
			l.reportf("providers: kept model readings unreadable; starting without them: %w", err)
		}
		return
	}
	if err := json.Unmarshal(raw, &l.byHost); err != nil {
		l.byHost = map[string][]router.ServedModel{}
		l.reportf("providers: kept model readings unreadable; starting without them: %w", err)
	}
}

func (l *liveReadings) reportf(format string, err error) {
	if l.report != nil {
		l.report(fmt.Errorf(format, err))
	}
}

// last is the kept reading of binding, and whether one is kept.
func (l *liveReadings) last(binding string) ([]router.ServedModel, bool) {
	if l == nil {
		return nil, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loadLocked()
	models, ok := l.byHost[binding]
	return slices.Clone(models), ok
}

// keep records reading as binding's last reading.
func (l *liveReadings) keep(binding string, reading []router.ServedModel) {
	l.keepUnless(binding, reading, nil)
}

// keepUnless records reading as binding's last reading unless retired has
// closed. A retired supervisor's reading is forgotten after its stop closes,
// under the same lock, so a late reading of a removed registration is never
// kept.
func (l *liveReadings) keepUnless(binding string, reading []router.ServedModel, retired <-chan struct{}) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-retired:
		return
	default:
	}
	l.loadLocked()
	if reading == nil {
		reading = []router.ServedModel{}
	}
	l.byHost[binding] = slices.Clone(reading)
	raw, err := json.Marshal(l.byHost)
	if err == nil {
		err = cas.ReplaceLimit(l.path, liveReadingsLimit, raw)
	}
	if err != nil {
		l.reportf("providers: the model reading was not kept: %w", err)
	}
}

// lastReadingOption is the router option that serves s's kept reading while
// it is stopped and keeps each new one.
func (p *runtimeProviders) lastReadingOption(s *providerSupervisor) router.NativeOption {
	binding := s.readingKey()
	last, _ := p.liveReadings.last(binding)
	return router.WithLastReading(last, func(reading []router.ServedModel) { p.liveReadings.keepUnless(binding, reading, s.stop) })
}

// forget drops binding's kept reading.
func (l *liveReadings) forget(binding string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loadLocked()
	if _, ok := l.byHost[binding]; !ok {
		return
	}
	delete(l.byHost, binding)
	raw, err := json.Marshal(l.byHost)
	if err == nil {
		err = cas.ReplaceLimit(l.path, liveReadingsLimit, raw)
	}
	if err != nil {
		l.reportf("providers: a removed provider's model reading was not dropped: %w", err)
	}
}

// forgetRetiredReading drops old's kept reading once old is halted and no
// current supervisor serves the same name and program, so a registration
// made again later starts without it.
func (p *runtimeProviders) forgetRetiredReading(old, next *providerSupervisor) {
	if p.liveReadings == nil || next != nil && next.readingKey() == old.readingKey() {
		return
	}
	p.liveReadings.forget(old.readingKey())
}

// wantsFirstReading reports whether s is an on-demand live-models provider
// with no kept reading: it starts once to be read, then stops.
func (s *providerSupervisor) wantsFirstReading() bool {
	d := s.file.Declaration
	if s.p == nil || s.p.liveReadings == nil || d.Activation != wire.ActivationOnDemand.String() || !d.liveModels() || len(d.Models) > 0 {
		return false
	}
	_, kept := s.p.liveReadings.last(s.readingKey())
	return !kept
}

// surveyReadyReading is s's survey readiness for a live-models host. A
// survey of a stopped provider with no kept reading asks for its first
// reading again.
func (s *providerSupervisor) surveyReadyReading() bool {
	if s.firstRead != nil && s.wantsFirstReading() && s.firstReadingDue() {
		select {
		case s.firstRead <- struct{}{}:
		default:
		}
	}
	return s.ready()
}

// takeFirstReading reads the ready child's models and keeps them.
func (s *providerSupervisor) takeFirstReading() {
	// Each page call is bounded by the client's own budget.
	reading, err := readModelPages(models.NewModelsClient(s.localFrameClient(liveReadingWait)).List)
	if err != nil {
		if s.p.report != nil {
			s.p.report(fmt.Errorf("provider %s: first model reading: %w", s.file.Declaration.Name, err))
		}
		return
	}
	s.p.liveReadings.keepUnless(s.readingKey(), reading, s.stop)
	s.p.notify("provider live models read")
}

// firstReadingDue reports whether a first-reading start may begin now.
func (s *providerSupervisor) firstReadingDue() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !time.Now().Before(s.readingRetryAt)
}

// firstReadingMissed spaces the next first-reading start after one that kept
// no reading: first by the start's own bound, then twice the last spacing,
// up to readingSpacingMax.
func (s *providerSupervisor) firstReadingMissed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readingSpacing <= 0 {
		s.readingSpacing = s.p.timing.firstReading
		if s.readingSpacing <= 0 {
			s.readingSpacing = router.SurveyBound
		}
	} else {
		s.readingSpacing = min(s.readingSpacing*2, readingSpacingMax)
	}
	s.readingRetryAt = time.Now().Add(s.readingSpacing)
}

// readingSpacingMax bounds the spacing between first-reading starts of a
// provider that keeps no reading.
const readingSpacingMax = 30 * time.Minute

// liveReadingWait bounds one first reading of a started provider.
const liveReadingWait = 30 * time.Second

// observeWait is the longest wait models@1 Observe allows. On a session
// whose hello offers parked waits the Observe parks with no end of its own;
// a timed one answers unchanged at its end and is asked again.
const observeWait = 30 * time.Second

// followModels holds one parked models@1 Observe on the running provider
// until ctx ends with the launch. Each change is read, kept and surveyed;
// it never starts the provider and keeps no timer of its own. While the
// provider cannot reach its engine the follow waits for the provider's next
// ready reading or the next request it is handed (wakeFollow). A provider
// that ends or refuses ends the follow until the next launch.
func (s *providerSupervisor) followModels(ctx context.Context) {
	client, closeClient := s.followClient(ctx)
	defer func() { closeClient() }()
	// fresh is whether no call has succeeded on client yet. A call that
	// fails after one succeeded reopens the client once: a kept session
	// ends at its binding's age limit and the follow rides across that.
	fresh := true
	failed := func(err error) bool {
		if fresh || ctx.Err() != nil {
			s.reportFollow(err)
			return true
		}
		slog.Debug("the model follow reopens its session with the provider", "provider", s.file.Declaration.Name, "error", err)
		closeClient()
		client, closeClient = s.followClient(ctx)
		fresh = true
		return false
	}
	version := ""
	for ctx.Err() == nil {
		seen, err := client.Observe(version, observeWait.Milliseconds())
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if failed(err) {
				return
			}
			continue
		}
		fresh = false
		switch seen.Outcome {
		case models.ModelListObservationOutcomeUnchanged:
			version = seen.Version
		case models.ModelListObservationOutcomeChanged:
			reading, err := readModelPages(client.List)
			if err != nil {
				if failed(err) {
					return
				}
				continue
			}
			version = seen.Version
			s.p.liveReadings.keepUnless(s.readingKey(), reading, s.stop)
			s.p.notify("provider live models changed")
		case models.ModelListObservationOutcomeUnavailable:
			select {
			case <-ctx.Done():
				return
			case <-s.followWake:
			}
		default:
			s.reportFollow(fmt.Errorf("models@1 observe: %s %s", seen.Outcome, seen.Reason))
			return
		}
	}
}

// followClient is the follow's models@1 client: a kept session with the
// provider, on which Observe parks when the provider's hello offers parked
// waits, or the provider's endpoint for one that keeps no session. Its
// close ends the session.
func (s *providerSupervisor) followClient(ctx context.Context) (*models.ModelsClient, func()) {
	named := s.localFrameClient(observeWait + liveReadingWait)
	if session, err := named.OpenSession(ctx); err == nil {
		s.followOpen.Add(1)
		var once sync.Once
		return models.NewModelsClient(session).WithContext(ctx), func() {
			once.Do(func() {
				_ = session.Close()
				s.followOpen.Add(-1)
			})
		}
	} else if !errors.Is(err, listen.ErrNoSession) {
		slog.Debug("the model follow keeps no session with the provider", "provider", s.file.Declaration.Name, "error", err)
	}
	return models.NewModelsClient(named.WithContext(ctx)), func() {}
}

// wakeFollow takes up a follow that waits while the provider's engine is
// unreachable; with no follow waiting it leaves one wake for the next.
func (s *providerSupervisor) wakeFollow() {
	select {
	case s.followWake <- struct{}{}:
	default:
	}
}

func (s *providerSupervisor) reportFollow(err error) {
	if s.p.report != nil {
		s.p.report(fmt.Errorf("provider %s: following its models: %w", s.file.Declaration.Name, err))
	}
}
