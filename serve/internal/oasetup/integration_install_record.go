package oasetup

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
)

// IntegrationInstallFile is the record an OpenAbstractions installer writes
// in an installed integration's folder under the machine root.
const IntegrationInstallFile = "connect.json"

// integrationInstallLimit bounds the bytes read from that record, which
// holds a format, a program path and two identifiers.
const integrationInstallLimit = 64 << 10

// IntegrationInstall is connect.json format 3. Install is new on every
// fresh install and kept by repair and upgrade. InstalledBy is the account
// whose desktop session ran the installer, absent for an IT tool's install.
// Format 2 names that account as Account.
type IntegrationInstall struct {
	Format      int    `json:"format"`
	Program     string `json:"program"`
	Install     string `json:"install"`
	InstalledBy string `json:"installed_by"`
	Account     string `json:"account"`
	// own marks a record under the account root: it names this account's
	// own install, and the account is the root's own.
	Own bool
}

// ReadIntegrationInstall reads folder's install record. Under the machine
// root it is format 2 or 3. Under the account root it is format 3 with an
// install id and no installed_by, and the account is the root's own. A
// missing or unreadable record reads as no
// install, with a log line for the unreadable one. The installer's
// connect.json.new, .rollback and .pending files are never read.
func ReadIntegrationInstall(folder string, machine bool) (IntegrationInstall, bool) {
	if folder == "" {
		return IntegrationInstall{}, false
	}
	path := filepath.Join(folder, IntegrationInstallFile)
	f, err := OpenSharedRead(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("applications: install record unreadable", "file", path, "error", err)
		}
		return IntegrationInstall{}, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, integrationInstallLimit+1))
	if err == nil && len(raw) > integrationInstallLimit {
		err = errors.New("larger than an install record")
	}
	var r IntegrationInstall
	if err == nil {
		err = json.Unmarshal(raw, &r)
	}
	if err == nil && r.Format != 2 && r.Format != 3 {
		err = errors.New("format is neither 2 nor 3")
	}
	if err == nil && !machine && (r.Format != 3 || r.Install == "" || r.InstalledBy != "" || r.Account != "") {
		err = errors.New("an account root's record is format 3 with an install id and names no account")
	}
	if err != nil {
		slog.Warn("applications: install record unreadable", "file", path, "error", err)
		return IntegrationInstall{}, false
	}
	if r.Format == 2 {
		r.InstalledBy = r.Account
	}
	r.Account = ""
	r.Own = !machine
	return r, true
}

// installedBy reports whether account ran the installer of r. An account
// root's record is read only by its own account's runtime.
func (r IntegrationInstall) InstalledByAccount(account string) bool {
	if r.Own {
		return account != ""
	}
	return r.InstalledBy != "" && strings.EqualFold(r.InstalledBy, account)
}
