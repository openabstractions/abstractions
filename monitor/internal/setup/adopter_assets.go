package setup

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"reflect"
	"regexp"
	"strings"
)

//go:embed adopter_assets.json
var adopterAssetsJSON []byte

const maxReleaseAssetBytes = 2 * 1024 * 1024 * 1024

type adopterAssetPins struct {
	Schema     int    `json:"schema"`
	ReleaseTag string `json:"release_tag"`
	// Apps are the release's app rows. Setup reads only the shared engine
	// archive's row; every other row is the app package's own metadata and
	// stays unread.
	Apps []json.RawMessage `json:"apps"`
	// shared is the shared engine archive's row, when the release has one.
	shared *adopterAssetPin
	// Extensions are the per-user packages that integrate official apps.
	Extensions []adopterExtensionPin `json:"extensions,omitempty"`
	// Integrations are the catalog entries of released app integrations,
	// earlier releases included (IntegrationRelease).
	Integrations []IntegrationRelease `json:"integrations,omitempty"`
	// ReleaseAdmission is passive release metadata. The release facts owner
	// validates it; Setup derives its catalog exclusively from the app pins.
	ReleaseAdmission json.RawMessage `json:"release_admission,omitempty"`
	// LinuxPackages are the release's Linux app packages: passive release
	// metadata the release steps validate and publish attaches.
	LinuxPackages json.RawMessage `json:"linux_packages,omitempty"`
}

type adopterAssetPin struct {
	ID              string `json:"id"`
	BinaryZIP       string `json:"binary_zip"`
	BinarySHA256    string `json:"binary_sha256"`
	BinaryBytes     int64  `json:"binary_bytes"`
	SourceZIP       string `json:"source_zip"`
	SourceSHA256    string `json:"source_sha256"`
	SourceBytes     int64  `json:"source_bytes"`
	SourceCommit    string `json:"source_commit"`
	SourceURL       string `json:"source_url"`
	Signer          string `json:"signer"`
	Version         string `json:"version"`
	Platform        string `json:"platform"`
	PeakBytes       int64  `json:"peak_bytes"`
	License         string `json:"license"`
	Publisher       string `json:"publisher"`
	InstallIdentity string `json:"install_identity"`
	Action          string `json:"action"`
	// RecordsSHA256 pins an archive's Python RECORD set.
	RecordsSHA256 string `json:"records_sha256,omitempty"`
}

// adopterExtensionPin is the shared release document for per-user MSIs.
// ProductCode selects Windows Installer registration. ConnectorSHA256 pins
// a connector installed into an existing desktop app's extension folder.
type adopterExtensionPin struct {
	ID              string `json:"id"`
	File            string `json:"file"`
	SHA256          string `json:"sha256"`
	Bytes           int64  `json:"bytes"`
	Version         string `json:"version"`
	ProductCode     string `json:"product_code,omitempty"`
	PackageCode     string `json:"package_code,omitempty"`
	UpgradeCode     string `json:"upgrade_code,omitempty"`
	ConnectorSHA256 string `json:"connector_sha256,omitempty"`
	ConnectorBytes  int64  `json:"connector_bytes,omitempty"`
}

var (
	assetNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.zip$`)
	assetSHA         = regexp.MustCompile(`^[0-9a-f]{64}$`)
	assetCommit      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	assetTag         = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	assetIdentity    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	extensionFile    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.msi$`)
)

func exactJSONFields(value any) map[string]bool {
	fields := map[string]bool{}
	typeOf := reflect.TypeOf(value)
	for i := 0; i < typeOf.NumField(); i++ {
		name, _, _ := strings.Cut(typeOf.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			fields[name] = true
		}
	}
	return fields
}

func checkJSONKeys(dec *json.Decoder, allowed map[string]bool) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok || seen[key] || (allowed != nil && !allowed[key]) {
				return fmt.Errorf("duplicate or unknown JSON key %v", keyToken)
			}
			seen[key] = true
			var childKeys map[string]bool
			if allowed != nil {
				switch key {
				case "extensions":
					childKeys = exactJSONFields(adopterExtensionPin{})
				case "integrations":
					childKeys = exactJSONFields(IntegrationRelease{})
				}
			}
			if err := checkJSONKeys(dec, childKeys); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	case json.Delim('['):
		for dec.More() {
			if err := checkJSONKeys(dec, allowed); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	default:
		return nil
	}
}

// The shared archive's release row names the engine choice, while Setup
// installs its single compiled component. Keep both lookups on that choice.
func sharedAdopterArchiveChoice() (Choice, bool) {
	for _, choice := range compiledCatalog().Choices {
		if choice.ID == PyTorch && !choice.Application && len(choice.Components) == 1 {
			return choice, true
		}
	}
	return Choice{}, false
}

func parseAdopterAssets(data []byte) (adopterAssetPins, error) {
	keys := json.NewDecoder(bytes.NewReader(data))
	if err := checkJSONKeys(keys, exactJSONFields(adopterAssetPins{})); err != nil {
		return adopterAssetPins{}, err
	}
	if _, err := keys.Token(); !errors.Is(err, io.EOF) {
		return adopterAssetPins{}, errors.New("unexpected JSON content after app pins")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var pins adopterAssetPins
	if err := dec.Decode(&pins); err != nil {
		return pins, err
	}
	if (pins.Schema != 1 && pins.Schema != 2) || !assetTag.MatchString(pins.ReleaseTag) || pins.Apps == nil {
		return pins, errors.New("invalid app pin schema, release tag or apps list")
	}
	for _, release := range pins.Integrations {
		if err := release.validate(); err != nil {
			return pins, err
		}
	}
	names := map[string]bool{}
	archiveChoice, hasArchive := sharedAdopterArchiveChoice()
	for _, row := range pins.Apps {
		var named struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(row, &named); err != nil {
			return pins, err
		}
		if !hasArchive || named.ID != string(archiveChoice.ID) {
			continue
		}
		if pins.shared != nil {
			return pins, fmt.Errorf("duplicate adopter app %q", named.ID)
		}
		app, err := parseSharedArchiveRow(row)
		if err != nil {
			return pins, err
		}
		for _, name := range []string{app.BinaryZIP, app.SourceZIP} {
			if !assetNamePattern.MatchString(name) || names[name] {
				return pins, fmt.Errorf("invalid or duplicate adopter asset %q", name)
			}
			names[name] = true
		}
		if !assetSHA.MatchString(app.BinarySHA256) || !assetSHA.MatchString(app.SourceSHA256) ||
			app.BinaryBytes <= 0 || app.BinaryBytes >= maxReleaseAssetBytes ||
			app.SourceBytes <= 0 || app.SourceBytes >= maxReleaseAssetBytes ||
			!assetCommit.MatchString(app.SourceCommit) || app.Signer != "unsigned" ||
			app.Platform != "windows/amd64" || app.PeakBytes < app.BinaryBytes ||
			app.License == "" || app.Publisher == "" || app.Action != "archive_per_user" ||
			app.Version == "" || !assetIdentity.MatchString(app.InstallIdentity) || app.RecordsSHA256 != "" {
			return pins, fmt.Errorf("invalid pin metadata for %q", app.ID)
		}
		if err := app.artifact(pins.ReleaseTag).validate(); err != nil {
			return pins, fmt.Errorf("%s: %w", app.ID, err)
		}
		pins.shared = &app
	}
	// Extensions are passive: an app's own installer installs its
	// integration.
	extensions := map[string]bool{}
	for _, extension := range pins.Extensions {
		if extensions[extension.ID] {
			return pins, fmt.Errorf("unexpected or duplicate extension %q", extension.ID)
		}
		if extension.hasProductIdentity() {
			// A desktop integration package is its app's own installer's.
			slog.Warn("release extension {id} is a desktop integration package; it is left out", "component", "setup", "id", extension.ID)
		} else if err := extension.validateConnector(names); err != nil {
			return pins, err
		}
		extensions[extension.ID] = true
	}
	return pins, nil
}

func (p adopterExtensionPin) validateConnector(names map[string]bool) error {
	if !extensionFile.MatchString(p.File) || names[p.File] || !assetSHA.MatchString(p.SHA256) ||
		p.Bytes <= 0 || p.Bytes >= 64<<20 || p.Version == "" ||
		(p.ConnectorSHA256 != "" || p.ConnectorBytes != 0) && (!assetSHA.MatchString(p.ConnectorSHA256) || p.ConnectorBytes <= 0 || p.ConnectorBytes >= 64<<20) {
		return fmt.Errorf("invalid extension pin %q", p.ID)
	}
	names[p.File] = true
	return nil
}

// parseSharedArchiveRow reads the shared engine archive's row with its exact
// fields.
func parseSharedArchiveRow(row json.RawMessage) (adopterAssetPin, error) {
	var app adopterAssetPin
	if err := checkJSONKeys(json.NewDecoder(bytes.NewReader(row)), exactJSONFields(adopterAssetPin{})); err != nil {
		return app, err
	}
	dec := json.NewDecoder(bytes.NewReader(row))
	dec.DisallowUnknownFields()
	err := dec.Decode(&app)
	return app, err
}

// artifact is the shared archive row's download.
func (app adopterAssetPin) artifact(tag string) *Artifact {
	return &Artifact{Version: app.Version, SourceCommit: app.SourceCommit,
		SourceURL: app.SourceURL, Platform: app.Platform,
		URL: releaseAssetURL(tag, app.BinaryZIP), SHA256: app.BinarySHA256,
		Bytes: app.BinaryBytes, PeakBytes: app.PeakBytes, License: app.License,
		Publisher: app.Publisher, Signature: app.Signer,
		InstallIdentity: app.InstallIdentity, Action: app.Action,
		SourceArchiveURL: releaseAssetURL(tag, app.SourceZIP), SourceArchiveSHA256: app.SourceSHA256,
		SourceArchiveBytes: app.SourceBytes, RecordsSHA256: app.RecordsSHA256}
}

func releaseAssetURL(tag, name string) string {
	return "https://github.com/openabstractions/redist/releases/download/" +
		url.PathEscape(tag) + "/" + url.PathEscape(name)
}

func projectAdopterAssets(c *Catalog, goos, goarch string, data []byte) error {
	pins, err := parseAdopterAssets(data)
	if err != nil {
		return err
	}
	if goos != "windows" || goarch != "amd64" {
		return nil
	}
	c.IntegrationReleases = pins.Integrations
	if pins.shared == nil {
		return nil
	}
	archiveChoice, _ := sharedAdopterArchiveChoice()
	for i := range c.Components {
		if strings.EqualFold(c.Components[i].ID, archiveChoice.Components[0]) {
			c.Components[i].Pending = ""
			c.Components[i].Artifact = pins.shared.artifact(pins.ReleaseTag)
		}
	}
	return nil
}

var archiveMemberName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func validArchiveMember(name string) bool {
	if !archiveMemberName.MatchString(name) || strings.HasSuffix(name, ".") {
		return false
	}
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	return !regexp.MustCompile(`^(COM|LPT)[1-9]$`).MatchString(stem)
}
