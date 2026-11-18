package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The package feed (releases.FeedAddress) is read on the Catalog's behalf.
// The last copy whose signature verified stays in the account's data folder,
// so the Catalog lists it, with the time it was checked, when the feed
// cannot be read.

const (
	feedCopyName      = "package-feed.json"
	feedSignatureName = "package-feed.json.sig"
)

// appFeedFolder is the folder of the checked copy; tests replace it.
var appFeedFolder = func() (string, error) {
	local, err := layout.AccountData()
	if err != nil {
		return "", err
	}
	return filepath.Join(local, "catalog"), nil
}

// appFeedFetch reads one address of the feed, at most limit bytes, through
// OpenAbstractions' download service; the signature is the check. Tests
// replace it.
var appFeedFetch = func(ctx context.Context, address string, limit int64) ([]byte, error) {
	return setup.PublicTransfer{Machine: panelMachine(), LocalOnly: true}.FetchSignedDocument(ctx, address, limit)
}

// appFeedFirstRead starts one read of the feed in the background on the
// Catalog's first list of the run.
var appFeedFirstRead sync.Once

func startAppFeedRead() {
	if appFeedKey() == nil {
		// A build with no release key verifies no feed; it reads none.
		return
	}
	appFeedFirstRead.Do(func() {
		//unchecked: refreshAppFeed writes its own log line
		go func() { _ = refreshAppFeed(context.Background()) }()
	})
}

// errOlderFeed refuses a feed whose list was published before the kept copy's.
var errOlderFeed = errors.New("its list was published before the kept copy's; the kept copy stays")

// catalogSerial is the serial of the list a releases document carries, 0
// when it carries none.
func catalogSerial(doc []byte) int64 {
	list, ok := releasesCatalog(doc)
	if !ok {
		return 0
	}
	return list.Serial
}

// appFeedKey is the release key the feed verifies with; tests replace it.
var appFeedKey = releases.FeedKey

// feedState is what the last read of the feed in this run found.
var feedState struct {
	sync.Mutex
	tried, failed bool
}

// refreshAppFeed reads the feed and its signature, and keeps the document
// once its signature verifies. A failure keeps the last checked copy and
// writes one log line.
func refreshAppFeed(ctx context.Context) error {
	err := func() error {
		doc, err := appFeedFetch(ctx, releases.FeedAddress, releases.FeedLimit)
		if err != nil {
			return err
		}
		sig, err := appFeedFetch(ctx, releases.FeedSignatureAddress, releases.FeedSignatureLimit)
		if err != nil {
			return err
		}
		if _, _, err := releases.VerifyFeed(doc, sig, appFeedKey()); err != nil {
			return err
		}
		if _, kept, _, ok := checkedAppFeedDocument(); ok && catalogSerial(doc) < catalogSerial(kept) {
			return errOlderFeed
		}
		folder, err := appFeedFolder()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(folder, 0o700); err != nil {
			return err
		}
		if err := cas.ReplaceLimit(filepath.Join(folder, feedCopyName), releases.FeedLimit, doc); err != nil {
			return err
		}
		return cas.ReplaceLimit(filepath.Join(folder, feedSignatureName), releases.FeedSignatureLimit, sig)
	}()
	feedState.Lock()
	feedState.tried, feedState.failed = true, err != nil && !errors.Is(err, errOlderFeed)
	feedState.Unlock()
	if err != nil {
		slog.Warn("the package feed could not be read: {cause}", "component", "catalog", "cause", err)
	}
	return err
}

// checkedAppFeed is the last copy of the feed whose signature verifies now,
// and when it was kept. ok is false when there is none.
func checkedAppFeed() (rows []releases.Row, checked time.Time, ok bool) {
	rows, _, checked, ok = checkedAppFeedDocument()
	return rows, checked, ok
}

// checkedAppFeedDocument is checkedAppFeed with the document's bytes.
func checkedAppFeedDocument() (rows []releases.Row, doc []byte, checked time.Time, ok bool) {
	folder, err := appFeedFolder()
	if err != nil {
		return nil, nil, time.Time{}, false
	}
	path := filepath.Join(folder, feedCopyName)
	doc, err = cas.ReadLimit(path, releases.FeedLimit)
	if err != nil {
		return nil, nil, time.Time{}, false
	}
	sig, err := cas.ReadLimit(filepath.Join(folder, feedSignatureName), releases.FeedSignatureLimit)
	if err != nil {
		return nil, nil, time.Time{}, false
	}
	if _, rows, err = releases.VerifyFeed(doc, sig, appFeedKey()); err != nil {
		if !errors.Is(err, releases.ErrFeedSignature) {
			slog.Warn("the kept package feed is unreadable: {cause}", "component", "catalog", "cause", err)
		}
		return nil, nil, time.Time{}, false
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, time.Time{}, false
	}
	return rows, doc, info.ModTime(), true
}

// appFeedOffline reports whether the last read of the feed failed and a
// checked copy stands in, and when that copy was kept.
func appFeedOffline() (time.Time, bool) {
	feedState.Lock()
	failed := feedState.tried && feedState.failed
	feedState.Unlock()
	if !failed {
		return time.Time{}, false
	}
	_, checked, ok := checkedAppFeed()
	return checked, ok
}

// feedAppCatalog is the list of things to add in the last checked copy of
// the feed, and when it was kept. ok is false with no checked copy or one
// that carries no list.
func feedAppCatalog() (appCatalog, time.Time, bool) {
	_, doc, checked, ok := checkedAppFeedDocument()
	if !ok {
		return appCatalog{}, time.Time{}, false
	}
	list, ok := releasesCatalog(doc)
	return list, checked, ok
}

// releasesCatalog is the list of things to add a releases document carries
// under "catalog"; ok is false when it carries none.
func releasesCatalog(doc []byte) (appCatalog, bool) {
	var table struct {
		Catalog *appCatalog `json:"catalog"`
	}
	if err := json.Unmarshal(doc, &table); err != nil {
		slog.Warn("the list of things to add in the releases table is unreadable: {cause}", "component", "catalog", "cause", err)
		return appCatalog{}, false
	}
	if table.Catalog == nil || len(table.Catalog.Entries) == 0 {
		return appCatalog{}, false
	}
	return *table.Catalog, true
}
