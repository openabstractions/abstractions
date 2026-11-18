package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	archive "github.com/openabstractions/abstraction-download/go/archive"
	downloadrec "github.com/openabstractions/abstraction-download/go/rec"
)

// The download archive's folder is the person's config@2 setting
// download.archive_folder (architect ruling 2026-11-23, B3). The runtime
// reads it through its own config service, and the archive keeps its state
// file's folder equal to it for the archive's other readers. A 0.8 install
// kept the folder in download-archive.json: the first 0.9.0 start writes it
// into the setting and leaves the file in place. nas_store, the job-folder
// backend's setting, is ignored with one log line per start.

const (
	archiveFolderKey = downloadrec.ArchiveFolderSetting
	nasStoreKey      = "nas_store"
	// archiveSettingFor is how long one reading of the setting answers.
	archiveSettingFor = 2 * time.Second
)

// importArchiveSetting writes a 0.8 state file's archive folder into the
// person's setting when the setting holds none. The runtime owns the config
// store and writes before its config service serves. The state file stays.
func importArchiveSetting(store casapi.Store, path string, report func(error)) {
	if store == nil {
		store, path = casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, config.UserPath()
	}
	folder := archive.Folder()
	if path == "" || folder == "" {
		return
	}
	snapshot, err := config.ReadTypedUserStore(store, path)
	if err != nil {
		report(fmt.Errorf("download archive: the setting was not read, so the folder in download-archive.json stays in force: %w", err))
		return
	}
	for _, entry := range snapshot.Entries {
		if entry.Key == archiveFolderKey && entry.Value != nil {
			return
		}
	}
	change := configwire.Change{Key: archiveFolderKey, Set: &configwire.Value{Kind: configwire.ValueKindText, Text: folder}}
	if _, applied, err := config.ReplaceTypedUserStore(store, path, snapshot.Revision, []configwire.Change{change}); err != nil || !applied {
		report(fmt.Errorf("download archive: the folder in download-archive.json was not written into the setting (applied %v): %v", applied, err))
		return
	}
	report(fmt.Errorf("download archive: the folder in download-archive.json is now the %s setting", archiveFolderKey))
}

// archiveSetting is the runtime's reading of the setting, kept for
// archiveSettingFor. A failed reading answers false for that time, and the
// archive reads its state file. One reading runs at a time, for the
// runtime's lifetime; each caller waits for it by its own deadline.
type archiveSetting struct {
	read   func(context.Context, []string) (configwire.ReadResult, error)
	report func(error)
	now    func() time.Time
	// life bounds a reading: the runtime's context. nil is unbounded.
	life context.Context

	// unbind returns the archive to its state file when the runtime stops.
	unbind func()

	mu       sync.Mutex
	at       time.Time
	folder   string
	ok       bool
	reported bool
	reading  *archiveReading
	// readOK closes when a reading answers the setting.
	readOK chan struct{}
}

// readable is closed by the next reading that answers the setting, whoever
// asked for it: a download, the Panel or a Config change.
func (s *archiveSetting) readable() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOK == nil {
		s.readOK = make(chan struct{})
	}
	return s.readOK
}

// archiveReading is one reading of the setting that callers share.
type archiveReading struct {
	done   chan struct{}
	folder string
	ok     bool
}

func (s *archiveSetting) get(ctx context.Context) (string, bool) {
	return s.getContext(ctx, false)
}

// fresh starts a reading, or joins the one in progress, past the kept answer.
func (s *archiveSetting) fresh(ctx context.Context) (string, bool) {
	return s.getContext(ctx, true)
}

func (s *archiveSetting) getContext(ctx context.Context, refresh bool) (string, bool) {
	if ctx.Err() != nil {
		return "", false
	}
	s.mu.Lock()
	if !refresh && !s.at.IsZero() && s.now().Sub(s.at) < archiveSettingFor {
		folder, ok := s.folder, s.ok
		s.mu.Unlock()
		return folder, ok
	}
	reading := s.reading
	if reading == nil {
		reading = &archiveReading{done: make(chan struct{})}
		s.reading = reading
		go s.readSetting(reading, s.read)
	}
	s.mu.Unlock()
	select {
	case <-reading.done:
		return reading.folder, reading.ok
	case <-ctx.Done():
		return "", false
	}
}

func (s *archiveSetting) readSetting(reading *archiveReading, read func(context.Context, []string) (configwire.ReadResult, error)) {
	life := s.life
	if life == nil {
		life = context.Background()
	}
	result, err := read(life, []string{archiveFolderKey, nasStoreKey})
	s.mu.Lock()
	defer func() {
		reading.folder, reading.ok = s.folder, s.ok
		if s.ok && s.readOK != nil {
			close(s.readOK)
			s.readOK = nil
		}
		s.reading = nil
		s.mu.Unlock()
		close(reading.done)
	}()
	// The reading answers from when it ended.
	s.at, s.folder, s.ok = s.now(), "", false
	if err != nil || result.Outcome != configwire.ReadOutcomeRead {
		return
	}
	found := false
	for _, entry := range result.Entries {
		switch entry.Key {
		case archiveFolderKey:
			found = true
			if entry.Value != nil && entry.Value.Kind == configwire.ValueKindText {
				s.folder = entry.Value.Text
			}
		case nasStoreKey:
			if !s.reported && entry.Value != nil && entry.Value.Text != "" && s.report != nil {
				s.report(fmt.Errorf("downloads: the %s setting is ignored; the download archive in Settings is the network folder downloads use", nasStoreKey))
			}
		}
	}
	s.reported = true
	s.ok = found
}

// useArchiveSetting makes service-effective Config the archive folder's authority.
func useArchiveSetting(life context.Context, options runtimeFlags, report func(error)) *archiveSetting {
	setting := &archiveSetting{report: report, now: time.Now, life: life, read: func(ctx context.Context, names []string) (configwire.ReadResult, error) {
		client, err := runtimeConfigClient(options)
		if err != nil {
			return configwire.ReadResult{}, err
		}
		return client.ReadTypedContext(ctx, names)
	}}
	setting.unbind = archive.UseFolderSettingContext(setting.get, setting.fresh)
	return setting
}

// accountArchiveMachinePath is the installed Config machine rung. Serve
// tests replace it before any runtime starts.
var accountArchiveMachinePath = config.MachinePath

// useAccountArchive lets an isolated runtime inherit the account's own
// archive setting without writing it into the isolated settings store.
func useAccountArchive(life context.Context, report func(error)) *archiveSetting {
	state, err := archive.StateFor("")
	if err != nil {
		report(fmt.Errorf("download archive: account state: %w", err))
		return nil
	}
	source := config.TypedSources{
		UserStore:   casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes},
		UserPath:    config.UserPath(),
		MachinePath: accountArchiveMachinePath(),
	}
	account := &archiveSetting{now: time.Now, life: life, read: func(_ context.Context, _ []string) (configwire.ReadResult, error) {
		entries, err := source.ReadKeys(map[string]bool{archiveFolderKey: true})
		if err != nil {
			report(fmt.Errorf("download archive: the account's setting in %s is unreadable: %w", source.UserPath, err))
		}
		return configwire.ReadResult{Outcome: configwire.ReadOutcomeRead, Entries: entries}, err
	}}
	account.unbind = archive.UseAccountFolderSettingContext(state, account.get, account.fresh)
	return account
}

// release stops the archive reading this setting through a runtime that
// has stopped. A later runtime's own binding stays.
func (s *archiveSetting) release() {
	if s != nil && s.unbind != nil {
		s.unbind()
	}
}

// archiveWorkersStarted lets tests see the archive workers start.
var archiveWorkersStarted = func() {}

func (s *archiveSetting) invalidate() {
	s.mu.Lock()
	s.at = time.Time{}
	s.mu.Unlock()
}

// startWorkers waits for a reading of the setting before touching the
// archive queue or inventory. The state file alone can be stale during
// runtime startup. Config serves once the host has started. A failed first
// reading is read again on a Config change or after any other reading
// answers, within the runtime's lifetime.
func (s *archiveSetting) startWorkers(ctx context.Context, changed func() <-chan struct{}, account *archiveSetting) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var userChanges, machineChanges <-chan struct{}
		if account != nil {
			if user, stop, err := configservice.NativeFileObservation(config.UserPath())(ctx); err == nil {
				defer stop()
				userChanges = user
			}
			if machine, stop, err := configservice.NativeFileObservation(accountArchiveMachinePath())(ctx); err == nil {
				defer stop()
				machineChanges = machine
			}
		}
		settingsChanged := changed()
		for ctx.Err() == nil {
			readable := s.readable()
			if _, known := s.getContext(ctx, false); known && ctx.Err() == nil {
				archive.ResumeStagedModels(ctx)
				archive.StartInventory()
				archiveWorkersStarted()
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-settingsChanged:
				settingsChanged = changed()
				s.invalidate()
			case <-readable:
			}
		}
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-settingsChanged:
				settingsChanged = changed()
			case _, ok := <-userChanges:
				if !ok {
					userChanges = nil
					continue
				}
			case _, ok := <-machineChanges:
				if !ok {
					machineChanges = nil
					continue
				}
			}
			s.invalidate()
			if account != nil {
				account.invalidate()
			}
			archive.ResumeWrites()
		}
	}()
	return func() {
		cancel()
		<-done
		archive.StopInventory()
	}
}
