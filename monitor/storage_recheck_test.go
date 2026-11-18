package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The candidates route names when the page lists again: the runtime's
// Grace and a second while a row is still checking, and a renewal well
// inside a ticket's life once every row is ready.
func TestStorageCandidatesNameTheNextCheck(t *testing.T) {
	saved := storageRows
	t.Cleanup(func() { storageRows = saved })
	handler := (&servicePanel{}).handler("test-key")
	for _, c := range []struct {
		name string
		rows []storageRemovalRow
		want int64
	}{
		{"checking", []storageRemovalRow{{Name: "a", Kind: "file"}, {Name: "b", Kind: "model", Ready: true, Target: "t"}}, (storageservice.PanelRemovalGrace + 1e9).Milliseconds()},
		{"ready", []storageRemovalRow{{Name: "b", Kind: "model", Ready: true, Target: "t"}, {Name: "c", Kind: "file", NeedsAdministrator: true}}, storageservice.PanelRemovalRecheck(false).Milliseconds()},
	} {
		storageRows = func(context.Context, string) ([]storageRemovalRow, string, error) { return c.rows, "", nil }
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/storage/candidates?k=test-key", nil)
		r.Header.Set("X-Panel-Key", "test-key")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var got struct {
			RecheckMS int64 `json:"recheck_ms"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s %v", c.name, w.Code, w.Body, err)
		}
		if got.RecheckMS != c.want {
			t.Fatalf("%s: recheck_ms %d, want %d", c.name, got.RecheckMS, c.want)
		}
	}
}
