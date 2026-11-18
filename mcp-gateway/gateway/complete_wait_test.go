package gateway

import (
	"context"
	"encoding/json"
	"testing"
)

func TestCompleteSchemaKeepsInitialAndResumeModesExclusive(t *testing.T) {
	schema, err := completeSchema().Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"model":"m","prompt":"p","hosting":"local"}`, `{"model":"m","prompt":"p","hosting":"hosted","credential":"mine","max_output":42}`, `{"operation_id":"op","cursor":0}`} {
		var v any
		json.Unmarshal([]byte(raw), &v)
		if err := schema.Validate(v); err != nil {
			t.Fatalf("valid %s: %v", raw, err)
		}
	}
	for _, raw := range []string{`{"model":"m","prompt":"p"}`, `{"operation_id":"op"}`, `{"operation_id":"op","cursor":0,"model":"m"}`, `{"operation_id":"op","cursor":0,"max_output":0}`, `{"model":"m","prompt":"p","hosting":"local","cursor":0}`} {
		var v any
		json.Unmarshal([]byte(raw), &v)
		if err := schema.Validate(v); err == nil {
			t.Fatalf("invalid %s", raw)
		}
	}
	b, err := json.Marshal(CompleteOutput{State: "working", Outcome: "pending", OperationID: "op", Cursor: 0})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	json.Unmarshal(b, &out)
	if _, ok := out["cursor"]; !ok {
		t.Fatal("zero resume cursor omitted")
	}
}

func TestCompleteResumeRejectsMixedAndForeignInput(t *testing.T) {
	oa, f := startCompletionFixture(t, true, "complete")
	zero := int64(0)
	for _, in := range []CompleteInput{{OperationID: "operation", Cursor: &zero, Model: "new"}, {OperationID: "operation"}, {Cursor: &zero}, {Model: "chosen/model", Hosting: "local"}, {Model: "chosen/model", Prompt: "prompt"}} {
		if _, err := oa.Complete(context.Background(), in); err == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
	if _, err := oa.Complete(context.Background(), CompleteInput{OperationID: "foreign", Cursor: &zero}); err == nil {
		t.Fatal("foreign handle accepted")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 0 || f.cancels != 0 {
		t.Fatal("invalid resume executed or cancelled")
	}
}
