package win

import (
	"context"
	"net/http"
	"syscall"
	"testing"
	"unsafe"
)

// The painted barrier returns on a real WebView2 window once its loaded page
// has been composited and presented.
func TestWebView2PaintedBarrierCompletes(t *testing.T) {
	if !WebView2Available() {
		t.Skip("WebView2 Runtime is not installed")
	}
	const origin = "https://painted.oa.test"
	const title = "OA painted barrier test"
	var painted func(context.Context) error
	result := make(chan error, 1)
	resources := &Resources{Origin: origin,
		BindPainted: func(barrier func(context.Context) error) { painted = barrier },
		Serve: func(ctx context.Context, r ResourceRequest) ResourceResponse {
			if r.URL == origin+"/loaded" {
				result <- painted(t.Context())
				name, _ := syscall.UTF16PtrFromString(title)
				if h, _, _ := testFindWindow.Call(0, uintptr(unsafe.Pointer(name))); h != 0 {
					postMessage.Call(h, 0x10, 0, 0) //unchecked: the test reads the barrier result, not the close
				}
				return ResourceResponse{Status: http.StatusNoContent}
			}
			header := http.Header{"Content-Type": {"text/html"}}
			return ResourceResponse{Status: http.StatusOK, Header: header, Body: []byte(
				`<!doctype html><html><body><h1>Painted</h1><script>addEventListener('load',function(){fetch('/loaded',{method:'POST'})})</script></body></html>`)}
		}}
	if !OpenWebView2(title, 640, 480, 320, 240, origin+"/", resources, nil, nil) {
		t.Fatal("the WebView2 window did not open")
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("painted: %v", err)
		}
	default:
		t.Fatal("the page never reported its load")
	}
}

var testFindWindow = user32.NewProc("FindWindowW")
