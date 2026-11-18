package setup

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// msiProperties reads a Windows Installer command line of NAME=value pairs.
func msiProperties(command string) map[string]string {
	out := map[string]string{}
	for _, field := range strings.Fields(command) {
		name, value, _ := strings.Cut(field, "=")
		out[name] = strings.Trim(value, `"`)
	}
	return out
}

var refusalAction = regexp.MustCompile(`<Custom Action="(RefuseAccountScope\w*)"[^>]*Condition="([^"]*)"`)

// refusalFires evaluates a refusal condition made of terms joined by AND:
// NAME, NOT NAME, NAME=value and NAME<>value. Every OAMACHINE* detector
// reads as found and Installed as absent: a first install over a machine
// copy, the case the elevated step meets.
func refusalFires(t *testing.T, condition string, props map[string]string) bool {
	t.Helper()
	condition = strings.ReplaceAll(condition, "&lt;&gt;", "<>")
	value := func(name string) string {
		if strings.HasPrefix(name, "OAMACHINE") {
			return "1"
		}
		if name == "Installed" {
			return ""
		}
		return props[name]
	}
	for _, term := range strings.Split(condition, " AND ") {
		term = strings.TrimSpace(term)
		var holds bool
		switch {
		case strings.HasPrefix(term, "NOT "):
			holds = value(strings.TrimSpace(strings.TrimPrefix(term, "NOT "))) == ""
		case strings.Contains(term, "<>"):
			name, want, _ := strings.Cut(term, "<>")
			holds = value(name) != want
		case strings.Contains(term, "="):
			name, want, _ := strings.Cut(term, "=")
			holds = value(name) == want
		case regexp.MustCompile(`^\w+$`).MatchString(term):
			holds = value(term) != ""
		default:
			t.Fatalf("refusal condition term %q is not read by this test", term)
		}
		if !holds {
			return false
		}
	}
	return true
}

func TestTheElevatedMachineInstallPassesEveryPackagesScopeCheck(t *testing.T) {
	// The package sources are published apart from the Panel.
	kinds := map[string]string{
		"integration": privateInput(t, "..", "..", "..", "installer", "integrations", "integration.wxs"),
		"app":         privateInput(t, "..", "..", "..", "installer", "apps", "app.wxs"),
		"extension":   privateInput(t, "..", "..", "..", "installer", "apps", "extension.wxs"),
		"engine":      privateInput(t, "..", "..", "..", "installer", "engines", "engine.wxs"),
	}
	elevated := msiProperties(integrationInstallProperties(DesktopIntegration{Elevated: true}, false, false))
	if elevated["ALLUSERS"] != "1" {
		t.Fatalf("the elevated machine install passes ALLUSERS=%q", elevated["ALLUSERS"])
	}
	if installUILevel(DesktopIntegration{Elevated: true}) != installUILevelNone {
		t.Fatal("the elevated machine install shows Windows Installer's own window")
	}
	account := msiProperties(integrationInstallProperties(DesktopIntegration{}, false, false))
	refusedBefore := false
	for kind, path := range kinds {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range refusalAction.FindAllStringSubmatch(string(text), -1) {
			if refusalFires(t, m[2], elevated) {
				t.Errorf("the %s package refuses the elevated machine install with %s", kind, m[1])
			}
			refusedBefore = refusedBefore || refusalFires(t, m[2], account)
		}
	}
	if !refusedBefore {
		t.Fatal("no package refuses the package-scope command line: the conditions were not read")
	}
}
