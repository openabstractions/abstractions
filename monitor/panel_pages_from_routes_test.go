package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The pages the damaged-answer tests run are the pages the route table
// serves, the home page among them.
func TestPanelPagesComeFromTheRouteTable(t *testing.T) {
	pages := panelPages()
	for _, id := range []string{"status", "work", "downloads", "settings", "rights", "logs", "credentials", "machines"} {
		if !strings.Contains(pages[id], "<script>") {
			t.Errorf("the route table serves %s and the page list lacks its script", id)
		}
	}
}

// An answer word the shared reader does not know reads as could not be read
// and writes one Panel log line per thing and word.
func TestAnUnknownAnswerWordWritesOneLogLine(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	source, err := os.ReadFile("panel_shell.go")
	if err != nil {
		t.Fatal(err)
	}
	outcome := regexp.MustCompile(`(?m)^var oaOutcomeLogged=\{\};\nfunction oaOutcome\(.*$`).Find(source)
	if outcome == nil {
		t.Fatal("oaOutcome is not in panel_shell.go")
	}
	script := `const logged=[];console.warn=()=>{};function oaReportPanelFailure(call,cause){logged.push(cause)}
` + string(outcome) + `
const a=oaOutcome({page:'Ready'},'later','The list'),b=oaOutcome({page:'Ready'},'later','The list');oaOutcome({},'other','The list');
if(a!=='The list could not be read. Nothing is assumed.'||b!==a)throw Error('the sentence: '+a);
if(logged.length!==2||oaOutcome({page:'Ready'},'page','The list')!=='Ready')throw Error('log lines: '+JSON.stringify(logged));`
	if out, err := exec.CommandContext(t.Context(), node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A field a record leaves out, which the shared record reader fills with its
// default, writes one Panel log line per record type and field.
func TestAMissingFieldWritesOneLogLine(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	module, err := filepath.Abs(filepath.Join("static", "panel-records.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	script := `const logged=[];globalThis.oaReportPanelFailure=(call,cause)=>logged.push(cause);
const {reportDefaults}=await import(` + strconv.Quote("file:///"+filepath.ToSlash(module)) + `);
const view={resource:'gpu',capacity:0,held:3};
reportDefaults('resource.ResourceState','{"resource":"gpu","held":3}',view);
reportDefaults('resource.ResourceState','{"resource":"gpu","held":3}',view);
reportDefaults('resource.ResourceState','{"resource":"gpu","capacity":1,"held":3}',view);
if(logged.length!==1||logged[0]!=='resource.ResourceState: missing field capacity reads as its default')throw Error(JSON.stringify(logged));`
	if out, err := exec.CommandContext(t.Context(), node, "--input-type=module", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
