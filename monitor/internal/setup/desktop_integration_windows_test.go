package setup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopStagingPreservesThePreviousPackageOnRefusal(t *testing.T) {
	dir := t.TempDir()
	pin := DesktopIntegration{File: "opencode-0.8.0.msi", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("correct"))), Bytes: 7}
	source := filepath.Join(t.TempDir(), pin.File)
	target := filepath.Join(dir, pin.File)
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(target, "previous")
	write(source, "changed")
	reviewTarget := func(want string) {
		t.Helper()
		raw, err := os.ReadFile(target)
		if err != nil || string(raw) != want {
			t.Fatalf("published bytes %q (%v), want %q", raw, err, want)
		}
		staged, err := filepath.Glob(filepath.Join(dir, pin.File+".*.tmp"))
		if err != nil || len(staged) != 0 {
			t.Fatalf("temporary files remain: %v (%v)", staged, err)
		}
	}
	if err := pin.publishStaged(t.Context(), dir, source); err == nil {
		t.Fatal("a changed stream was published")
	}
	reviewTarget("previous")
	write(source, "correct")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := pin.publishStaged(ctx, dir, source); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled staging returned %v", err)
	}
	reviewTarget("previous")
	if err := pin.publishStaged(t.Context(), dir, source); err != nil {
		t.Fatal(err)
	}
	reviewTarget("correct")
}

func TestDesktopPackageSelectionUsesNativePackageIdentity(t *testing.T) {
	const productCode = "{667063CC-A19F-4D30-A3A5-6AF67081776A}"
	const current = "{84D0E6D2-7BBB-47DB-9C4B-4133D0D26D10}"
	const earlier = "{A4EB3891-F0BC-45BF-A60A-741255BBDEAD}"
	const otherProduct = "{7A829572-0B2A-4BEF-83E8-9223E900DECF}"
	for _, tc := range []struct {
		name, product, assignment, observed, pin, action string
		reinstall, refused                               bool
	}{
		{"absent", "", "", "", current, "install", false, false},
		{"current package", productCode, "0", current, current, "repair", true, false},
		{"same-product rebuild", productCode, "0", earlier, current, "update", true, false},
		{"same-version replacement product", otherProduct, "0", earlier, current, "update", false, false},
		{"unrecognizable registration", productCode, "0", "not a code", current, "", false, true},
		{"machine-wide package", productCode, "1", current, current, "", false, true},
		{"legacy Catalog", productCode, "0", "", "", "repair", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin := DesktopIntegration{ProductCode: productCode, PackageCode: tc.pin, UpgradeCode: "{8E0B8005-0E00-5720-9556-E5B984F15A96}"}
			related := func(upgrade string) ([]string, error) {
				if upgrade != pin.UpgradeCode {
					t.Fatalf("unexpected family %q", upgrade)
				}
				if tc.product == "" {
					return nil, nil
				}
				return []string{tc.product}, nil
			}
			info := func(product, property string) (string, error) {
				if product != tc.product {
					t.Fatalf("unexpected registration %q", product)
				}
				switch property {
				case "AssignmentType":
					return tc.assignment, nil
				case "PackageCode":
					if tc.pin == "" || product != productCode || tc.assignment != "0" {
						t.Fatal("unsafe or unnecessary package identity lookup")
					}
					return tc.observed, nil
				default:
					t.Fatalf("unexpected property %q", property)
					return "", nil
				}
			}
			action, reinstall, err := pin.installerSelection(related, info)
			if action != tc.action || reinstall != tc.reinstall || (err != nil) != tc.refused {
				t.Fatalf("selection = %q %t %v", action, reinstall, err)
			}
		})
	}
}

func TestFirstIntegrationInstallRunsWithTheAppOpen(t *testing.T) {
	undeclared := DesktopIntegration{Title: "Fixture Agent", UpgradeCode: "{6F1D2C3B-4A5E-4F60-8172-93A4B5C6D7E8}"}
	if err := undeclared.runPackageWithHost(t.Context(), filepath.Join(t.TempDir(), "absent.msi"), "install", nil,
		func() (bool, error) { return true, nil }); !errors.Is(err, ErrDesktopIntegrationRunning) {
		t.Fatalf("a package that may replace the app's files installs with the app open: %v", err)
	}
	p := undeclared
	p.KeepsHostFiles = true
	asked := 0
	open := func() (bool, error) { asked++; return true, nil }
	missing := filepath.Join(t.TempDir(), "absent.msi")
	for _, action := range []string{"install", "update"} {
		asked = 0
		err := p.runPackageWithHost(t.Context(), missing, action, nil, open)
		if errors.Is(err, ErrDesktopIntegrationRunning) || asked != 0 {
			t.Fatalf("an %s with the app open = %v, asked %d times", action, err, asked)
		}
	}
}
