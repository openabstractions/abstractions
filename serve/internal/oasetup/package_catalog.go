package oasetup

import (
	"bytes"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
)

// MaxPackageCatalogBytes bounds one catalog read.
const MaxPackageCatalogBytes = 1 << 20

// PackageCatalog is one catalog root or the elevated installer wrote: a
// published-releases catalog, a build's own catalog, or the outgoing record
// of an update. Each line lists the SHA-256 of a program with the version of
// the build that produced it; one floor line gives the lowest supported
// version.
type PackageCatalog struct {
	floor   identity.FileVersion
	floored bool
	Valid   bool
	digests map[string]identity.FileVersion
}

// ParsePackageCatalog reads one catalog. Its lines end in LF. Exactly one is
// "floor <version>"; every other is "<sha256> <name> <version>": 64
// lowercase hex digits, a name and a version, separated by single spaces.
// Any other line voids the catalog's lines. A floor line that parsed counts
// even when the catalog is void.
func ParsePackageCatalog(data []byte) PackageCatalog {
	catalog := PackageCatalog{digests: map[string]identity.FileVersion{}}
	if len(data) == 0 || len(data) > MaxPackageCatalogBytes || data[len(data)-1] != '\n' {
		return catalog
	}
	floors, valid := 0, true
	for _, line := range bytes.Split(data[:len(data)-1], []byte("\n")) {
		text := string(line)
		if version, ok := strings.CutPrefix(text, "floor "); ok {
			floor, ok := identity.ParseFileVersion(version)
			floors++
			if !ok || floors > 1 {
				valid = false
				continue
			}
			catalog.floor, catalog.floored = floor, true
			continue
		}
		digest, rest, ok := strings.Cut(text, " ")
		cut := strings.LastIndexByte(rest, ' ')
		if !ok || !AgentHex(digest, 32) || cut <= 0 || strings.ContainsAny(rest, "\r\t") || strings.Contains(rest, "  ") {
			valid = false
			continue
		}
		version, ok := identity.ParseFileVersion(rest[cut+1:])
		if !ok {
			valid = false
			continue
		}
		if have, seen := catalog.digests[digest]; !seen || version.Compare(have) > 0 {
			catalog.digests[digest] = version
		}
	}
	if floors != 1 {
		valid = false
	}
	catalog.Valid = valid
	if !valid {
		catalog.digests = map[string]identity.FileVersion{}
	}
	return catalog
}

// PackageCatalogs are the machine-owned catalogs taken together. The
// effective floor is the highest floor line among them, so a rollback that
// brings an older catalog never lowers it.
type PackageCatalogs struct {
	floor   identity.FileVersion
	digests map[string]identity.FileVersion
	// unread is set when a catalog, or the folder's listing, was there and
	// was not read now: what it lists is not known.
	Unread error
}

// ErrCatalogNotMachineOwned is a catalog that fails the machine-owned
// check: it vouches for nothing, a definite answer.
var ErrCatalogNotMachineOwned = errors.New("applications: the package catalog is not machine-owned")

// ErrCatalogUnread is a catalog that was there and was not read now. A
// later reading can succeed.
var ErrCatalogUnread = errors.New("applications: a package catalog could not be read now")

// Vouch reports nil when a catalog lists digest at or above the effective
// floor. While a catalog was not read now the floor is not known, so it
// answers the unread cause; a digest no catalog lists answers ErrNotListed.
func (c PackageCatalogs) Vouch(digest string) error {
	if c.Unread != nil {
		return c.Unread
	}
	if c.Vouches(digest) {
		return nil
	}
	return ErrNotListed
}

// ErrNotListed is a digest no package catalog lists at or above its floor.
var ErrNotListed = errors.New("applications: no package catalog lists the image at or above its floor")

func JoinPackageCatalogs(catalogs []PackageCatalog) PackageCatalogs {
	joined := PackageCatalogs{digests: map[string]identity.FileVersion{}}
	for _, c := range catalogs {
		if c.floored && c.floor.Compare(joined.floor) > 0 {
			joined.floor = c.floor
		}
		for digest, version := range c.digests {
			if have, seen := joined.digests[digest]; !seen || version.Compare(have) > 0 {
				joined.digests[digest] = version
			}
		}
	}
	return joined
}

// VersionOf is the catalog-line version of digest, when a catalog lists it.
func (c PackageCatalogs) VersionOf(digest string) (identity.FileVersion, bool) {
	version, ok := c.digests[digest]
	return version, ok && digest != ""
}

// Vouches reports whether a catalog lists digest with a version at or above
// the effective floor.
func (c PackageCatalogs) Vouches(digest string) bool {
	version, ok := c.VersionOf(digest)
	return ok && version.Compare(c.floor) >= 0
}

// ReadCatalogFolder reads every *.sha256 in dir through read, which holds
// each file and checks it is machine-owned. A catalog that is gone, fails
// the check or does not parse lists nothing, with one log line; its floor
// counts when it parsed. A catalog not read for any other cause marks the
// catalogs unread, with one log line naming the cause.
func ReadCatalogFolder(dir string, names []string, read func(path string) ([]byte, error), logf func(string, ...any)) PackageCatalogs {
	var catalogs []PackageCatalog
	var unread error
	for _, name := range names {
		if !strings.HasSuffix(name, ".sha256") {
			continue
		}
		data, err := read(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrCatalogNotMachineOwned) {
			logf("applications: package catalog %s is ignored: %v", name, err)
			continue
		}
		if err != nil {
			logf("applications: package catalog %s was not read now; what it lists is not known: %v", name, err)
			unread = errors.Join(unread, ErrCatalogUnread, err)
			continue
		}
		c := ParsePackageCatalog(data)
		if !c.Valid {
			logf("applications: package catalog %s has a malformed line or no single floor; it lists nothing", name)
		}
		catalogs = append(catalogs, c)
	}
	joined := JoinPackageCatalogs(catalogs)
	joined.Unread = unread
	return joined
}

// UnreadCatalogs is the catalogs of a folder whose listing failed for a
// cause other than its absence.
func UnreadCatalogs(err error) PackageCatalogs {
	return PackageCatalogs{digests: map[string]identity.FileVersion{}, Unread: errors.Join(ErrCatalogUnread, err)}
}
