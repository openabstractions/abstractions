package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	"github.com/openabstractions/abstraction-download/go/archive"
	downloadrec "github.com/openabstractions/abstraction-download/go/rec"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-identity/listen"
)

// The download archive's folder is the person's config@2 setting
// download.archive_folder (architect ruling 2026-11-23, B3). The Panel reads
// and writes it through the runtime's config service; the archive package
// in this process reads it through panelArchiveFolder and keeps its state
// file's folder equal to it. nas_store, the retired network job folder, is
// read only to offer its share's root as the archive.

const (
	archiveFolderKey = downloadrec.ArchiveFolderSetting
	nasStoreKey      = "nas_store"
	// archiveSettingFor is how long one reading answers this process.
	archiveSettingFor = 2 * time.Second
)

// archiveConfig is where the Panel keeps the setting.
type archiveConfig interface {
	// read answers the archive folder and the retired nas_store value.
	read(ctx context.Context) (folder, nasStore string, err error)
	// write saves the archive folder; "" unsets it.
	write(ctx context.Context, folder string) error
}

// panelArchiveConfig is the runtime's config service; tests replace it.
var panelArchiveConfig archiveConfig = serviceArchiveConfig{}

type serviceArchiveConfig struct{}

func configTransport(ctx context.Context, contract string) (listen.FrameClient, error) {
	binding, err := panelMachine().ResolveService(ctx, contract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return listen.FrameClient{}, err
	}
	return binding.Transport(), nil
}

func (serviceArchiveConfig) read(ctx context.Context) (string, string, error) {
	transport, err := configTransport(ctx, (&wire.ConfigReaderV2Dispatcher{}).ServiceContract())
	if err != nil {
		return "", "", err
	}
	result, err := wire.NewConfigReaderV2Client(transport.WithContext(ctx)).Read([]string{archiveFolderKey, nasStoreKey})
	if err != nil {
		return "", "", err
	}
	if result.Outcome != wire.ReadOutcomeRead {
		return "", "", fmt.Errorf("settings: the download archive setting is %s", result.Outcome)
	}
	folder, nasStore, found := "", "", false
	for _, entry := range result.Entries {
		text := ""
		if entry.Value != nil && entry.Value.Kind == wire.ValueKindText {
			text = entry.Value.Text
		}
		switch entry.Key {
		case archiveFolderKey:
			folder, found = text, true
		case nasStoreKey:
			nasStore = text
		}
	}
	if !found {
		return "", "", errors.New("settings: the runtime has no download archive setting")
	}
	return folder, nasStore, nil
}

func (serviceArchiveConfig) write(ctx context.Context, folder string) error {
	transport, err := configTransport(ctx, (&wire.ConfigEditorV2Dispatcher{}).ServiceContract())
	if err != nil {
		return err
	}
	editor := wire.NewConfigEditorV2Client(transport.WithContext(ctx))
	change := wire.Change{Key: archiveFolderKey}
	if folder != "" {
		change.Set = &wire.Value{Kind: wire.ValueKindText, Text: folder}
	}
	// One conflict is another save landing between the read and the write;
	// the second reading decides.
	for range 2 {
		user, err := editor.ReadUser()
		if err != nil {
			return err
		}
		if user.Outcome != wire.ReadOutcomeRead || user.Snapshot == nil {
			return fmt.Errorf("settings: your settings are %s", user.Outcome)
		}
		result, err := editor.ReplaceUser(user.Snapshot.Revision, []wire.Change{change})
		if err != nil {
			return err
		}
		switch result.Outcome {
		case wire.ReplaceOutcomeApplied:
			return nil
		case wire.ReplaceOutcomeConflict:
			continue
		case wire.ReplaceOutcomeNotPermitted:
			return errors.New("your administrator set the download archive for this device")
		}
		return fmt.Errorf("settings: the download archive was not saved: %s", result.Outcome)
	}
	return errors.New("settings: the download archive changed elsewhere; try again")
}

// panelArchiveFolder is this process's reading of the setting, the archive
// package's folder source.
var panelArchiveFolder = &archiveFolderReading{}

// archiveFolderReading keeps one reading for archiveSettingFor. One reading
// runs at a time; the Config service bounds it (IPC-D1). Each caller waits
// for it by its own deadline (ruling 2026-12-06).
type archiveFolderReading struct {
	mu               sync.Mutex
	at               time.Time
	folder, nasStore string
	ok               bool
	reading          chan struct{}
}

func (r *archiveFolderReading) get(ctx context.Context) (string, bool) {
	if ctx.Err() != nil {
		return "", false
	}
	r.mu.Lock()
	if !r.at.IsZero() && time.Since(r.at) < archiveSettingFor {
		folder, ok := r.folder, r.ok
		r.mu.Unlock()
		return folder, ok
	}
	reading := r.reading
	if reading == nil {
		reading = make(chan struct{})
		r.reading = reading
		go r.read(reading)
	}
	r.mu.Unlock()
	select {
	case <-reading:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.folder, r.ok
	case <-ctx.Done():
		return "", false
	}
}

func (r *archiveFolderReading) read(reading chan struct{}) {
	folder, nasStore, err := panelArchiveConfig.read(context.Background())
	r.mu.Lock()
	r.at, r.folder, r.nasStore, r.ok = time.Now(), folder, nasStore, err == nil
	r.reading = nil
	r.mu.Unlock()
	close(reading)
}

// saved records a folder this process just wrote.
func (r *archiveFolderReading) saved(folder string) {
	r.mu.Lock()
	r.at, r.folder, r.ok = time.Now(), folder, true
	r.mu.Unlock()
}

// retiredJobFolder is the nas_store value of the last reading.
func (r *archiveFolderReading) retiredJobFolder(ctx context.Context) string {
	r.get(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nasStore
}

// useArchiveSetting makes the setting the archive's folder in this Panel.
func useArchiveSetting() { archive.UseFolderSettingContext(panelArchiveFolder.get, nil) }

// archiveOffer is the share root of a network job folder the person set in
// 0.8, which the archive row offers with a Use button while no archive is
// set (ruling B4); "" when there is none. Only a UNC share qualifies.
func archiveOffer(nasStore string) string {
	nasStore = strings.TrimSpace(nasStore)
	slashed := strings.ReplaceAll(nasStore, "/", `\`)
	rest, ok := strings.CutPrefix(slashed, `\\`)
	if !ok {
		return ""
	}
	parts := strings.Split(rest, `\`)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" || parts[0] == "." || parts[0] == "?" {
		return ""
	}
	root := filepath.Clean(`\\` + parts[0] + `\` + parts[1])
	if _, err := archive.CheckFolder(root); err != nil {
		return ""
	}
	return root
}
