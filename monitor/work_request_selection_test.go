package main

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// The Work page's Selection cell names the asked model when an explicit
// request was served by another file, written the way the model columns
// write it, and says nothing more when it was not.
func TestWorkPageSelectionNamesASubstitution(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	script, _ := json.Marshal(requestSelectionScript)
	fixture := `const assert=require('node:assert/strict'),vm=require('node:vm');const c={};vm.createContext(c);vm.runInContext(SCRIPT,c);
const say=r=>vm.runInContext('requestSelection('+JSON.stringify(r)+',h=>h,n=>"Model "+n)',c);
assert.equal(say({Entry:{Model:'qwen3:8b-q2_K'},PreferredModel:'qwen3:8b',Selection:'explicit_model'}),'Substituted for Model qwen3:8b');
assert.equal(say({Entry:{Model:'qwen3:8b'},PreferredModel:'Qwen3:8b',Selection:'explicit_model'}),'Asked for this model');
assert.equal(say({Entry:{Model:'m'},PreferredModel:'p',UnavailableHosts:['cloud'],Selection:'preferred_route_unavailable'}),'Preferred route unavailable (cloud)');`
	fixture = strings.Replace(fixture, "SCRIPT", string(script), 1)
	if out, err := exec.CommandContext(t.Context(), node, "-e", fixture).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}
