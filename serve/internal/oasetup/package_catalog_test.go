package oasetup

import (
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

func TestPackageCatalogParsesStrictly(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	good := "floor 0.9.1\n" + sha + " oa-claude-integration.exe 0.9.1\n"
	if c := ParsePackageCatalog([]byte(good)); !c.Valid || c.digests[sha] != (identity.FileVersion{0, 9, 1, 0}) || c.floor != (identity.FileVersion{0, 9, 1, 0}) {
		t.Fatalf("a good catalog: %+v", c)
	}
	for _, bad := range []string{
		"", sha + " a.exe 0.9.1\n", "floor 0.9.1\nfloor 0.9.1\n" + sha + " a.exe 0.9.1\n", "floor 0.9.1\r\n" + sha + " a.exe 0.9.1\n",
		"floor 0.9.1\n" + strings.ToUpper(sha) + " a.exe 0.9.1\n", "floor 0.9.1\n" + sha + "\n", "floor 0.9.1\n" + sha + " a.exe 0.9.1",
		"floor 0.9.1\n" + sha + " a.exe\n", "floor 0.9.1\n" + sha + " a.exe  0.9.1\n", "floor 0.9.1\n" + sha + " a.exe v0.9.1\n",
		"floor 0.9.1\n\n" + sha + " a.exe 0.9.1\n", "floor v0.9.1\n" + sha + " a.exe 0.9.1\n", "floor 0.9.65536\n" + sha + " a.exe 0.9.1\n",
		"floor 0.9.1\n" + strings.Repeat("x", MaxPackageCatalogBytes),
	} {
		if c := ParsePackageCatalog([]byte(bad)); c.Valid || len(c.digests) != 0 {
			t.Fatalf("a malformed catalog listed: %q", bad[:min(len(bad), 80)])
		}
	}
	// The highest floor line among the catalogs applies to every line, and a
	// void catalog's floor that parsed still counts: a rollback that brings
	// an older catalog never lowers it.
	older := ParsePackageCatalog([]byte("floor 0.9.0\n" + sha + " a.exe 0.9.0\n"))
	void := ParsePackageCatalog([]byte("floor 0.9.2\nnot a line\n"))
	joined := JoinPackageCatalogs([]PackageCatalog{older, void})
	if joined.Vouches(sha) || joined.floor != (identity.FileVersion{0, 9, 2, 0}) {
		t.Fatalf("the highest floor did not apply: %+v", joined)
	}
	if !JoinPackageCatalogs([]PackageCatalog{older}).Vouches(sha) {
		t.Fatal("a listed digest at the floor did not vouch")
	}
}
