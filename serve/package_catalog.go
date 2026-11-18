package main

import (
	"bytes"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
)

// maxPackageCatalogBytes bounds one catalog read.
const maxPackageCatalogBytes = 1 << 20

// packageCatalog is one catalog root or the elevated installer wrote: a
// published-releases catalog, a build's own catalog, or the outgoing record
// of an update. Each line lists the SHA-256 of a program with the version of
// the build that produced it; one floor line gives the lowest supported
// version.
type packageCatalog struct {
	floor   identity.FileVersion
	floored bool
	valid   bool
	digests map[string]identity.FileVersion
}

// parsePackageCatalog reads one catalog. Its lines end in LF. Exactly one is
// "floor <version>"; every other is "<sha256> <name> <version>": 64
// lowercase hex digits, a name and a version, separated by single spaces.
// Any other line voids the catalog's lines. A floor line that parsed counts
// even when the catalog is void.
func parsePackageCatalog(data []byte) packageCatalog {
	catalog := packageCatalog{digests: map[string]identity.FileVersion{}}
	if len(data) == 0 || len(data) > maxPackageCatalogBytes || data[len(data)-1] != '\n' {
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
		if !ok || !agentHex(digest, 32) || cut <= 0 || strings.ContainsAny(rest, "\r\t") || strings.Contains(rest, "  ") {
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
	catalog.valid = valid
	if !valid {
		catalog.digests = map[string]identity.FileVersion{}
	}
	return catalog
}

// packageCatalogs are the machine-owned catalogs taken together. The
// effective floor is the highest floor line among them, so a rollback that
// brings an older catalog never lowers it.
type packageCatalogs struct {
	floor   identity.FileVersion
	digests map[string]identity.FileVersion
	// unread is set when a catalog, or the folder's listing, was there and
	// was not read now: what it lists is not known.
	unread error
}

// errCatalogNotMachineOwned is a catalog that fails the machine-owned
// check: it vouches for nothing, a definite answer.
var errCatalogNotMachineOwned = errors.New("applications: the package catalog is not machine-owned")

// errCatalogUnread is a catalog that was there and was not read now. A
// later reading can succeed.
var errCatalogUnread = errors.New("applications: a package catalog could not be read now")

// vouch reports nil when a catalog lists digest at or above the effective
// floor. While a catalog was not read now the floor is not known, so it
// answers the unread cause; a digest no catalog lists answers errNotListed.
func (c packageCatalogs) vouch(digest string) error {
	if c.unread != nil {
		return c.unread
	}
	if c.vouches(digest) {
		return nil
	}
	return errNotListed
}

// errNotListed is a digest no package catalog lists at or above its floor.
var errNotListed = errors.New("applications: no package catalog lists the image at or above its floor")

func joinPackageCatalogs(catalogs []packageCatalog) packageCatalogs {
	joined := packageCatalogs{digests: map[string]identity.FileVersion{}}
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

// versionOf is the catalog-line version of digest, when a catalog lists it.
func (c packageCatalogs) versionOf(digest string) (identity.FileVersion, bool) {
	version, ok := c.digests[digest]
	return version, ok && digest != ""
}

// vouches reports whether a catalog lists digest with a version at or above
// the effective floor.
func (c packageCatalogs) vouches(digest string) bool {
	version, ok := c.versionOf(digest)
	return ok && version.Compare(c.floor) >= 0
}

// readCatalogFolder reads every *.sha256 in dir through read, which holds
// each file and checks it is machine-owned. A catalog that is gone, fails
// the check or does not parse lists nothing, with one log line; its floor
// counts when it parsed. A catalog not read for any other cause marks the
// catalogs unread, with one log line naming the cause.
func readCatalogFolder(dir string, names []string, read func(path string) ([]byte, error), logf func(string, ...any)) packageCatalogs {
	var catalogs []packageCatalog
	var unread error
	for _, name := range names {
		if !strings.HasSuffix(name, ".sha256") {
			continue
		}
		data, err := read(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errCatalogNotMachineOwned) {
			logf("applications: package catalog %s is ignored: %v", name, err)
			continue
		}
		if err != nil {
			logf("applications: package catalog %s was not read now; what it lists is not known: %v", name, err)
			unread = errors.Join(unread, errCatalogUnread, err)
			continue
		}
		c := parsePackageCatalog(data)
		if !c.valid {
			logf("applications: package catalog %s has a malformed line or no single floor; it lists nothing", name)
		}
		catalogs = append(catalogs, c)
	}
	joined := joinPackageCatalogs(catalogs)
	joined.unread = unread
	return joined
}

// unreadCatalogs is the catalogs of a folder whose listing failed for a
// cause other than its absence.
func unreadCatalogs(err error) packageCatalogs {
	return packageCatalogs{digests: map[string]identity.FileVersion{}, unread: errors.Join(errCatalogUnread, err)}
}
