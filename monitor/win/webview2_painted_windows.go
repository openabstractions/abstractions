package win

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

var (
	dwmFlush = dwmapi.NewProc("DwmFlush")
)

// ICoreWebView2CapturePreviewCompletedHandler from WebView2.h.
var iidCapturePreviewCompleted = newGUID(0x697e05e9, 0x3d8f, 0x45fa, [8]byte{0x96, 0xf4, 0x8f, 0xfe, 0x1e, 0xde, 0xda, 0xf5})

type capturePreviewCompletedHandler struct{ vtbl *handlerVtbl }

// painted returns once the page's current content has reached the window.
// CapturePreview completes after the WebView2 compositor has drawn a frame
// of the current page; DwmFlush then waits for DWM to present the next
// composition of the window, which carries that frame.
func (w *webView2Window) painted(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	started := make(chan error, 1)
	w.win.Do(func() {
		if !w.ready || w.failed != nil || w.webview == nil {
			started <- errors.New("the WebView2 page is not open")
			return
		}
		if w.paintHandler == nil {
			w.paintDone = make(chan uintptr, 1)
			done := w.paintDone
			invoke := func(this, result uintptr) uintptr {
				select {
				case done <- result:
				default:
				}
				return 0
			}
			w.paintHandler = &capturePreviewCompletedHandler{vtbl: &handlerVtbl{
				iUnknownVtbl: constUnknown(iidCapturePreviewCompleted),
				Invoke:       comProc(syscall.NewCallback(invoke)),
			}}
		}
		select {
		case <-w.paintDone:
		default:
		}
		stream, _, _ := shCreateMemStream.Call(0, 0) //unchecked: a nil stream is checked on the next line
		if stream == 0 {
			started <- errors.New("SHCreateMemStream returned no stream")
			return
		}
		hr := w.webview.vtbl.CapturePreview.call(uintptr(unsafe.Pointer(w.webview)), 0, stream, uintptr(unsafe.Pointer(w.paintHandler)))
		release(nativePointer(stream)) // CapturePreview holds its own reference until it completes
		if int32(hr) < 0 {
			started <- fmt.Errorf("CapturePreview: 0x%08x", uint32(hr))
			return
		}
		started <- nil
	})
	select {
	case err := <-started:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-w.ctx.Done():
		return errors.New("the WebView2 window closed")
	}
	select {
	case hr := <-w.paintDone:
		if int32(hr) < 0 {
			return fmt.Errorf("CapturePreview completed with 0x%08x", uint32(hr))
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-w.ctx.Done():
		return errors.New("the WebView2 window closed")
	}
	if hr, _, _ := dwmFlush.Call(); int32(hr) < 0 {
		return fmt.Errorf("DwmFlush: 0x%08x", uint32(hr))
	}
	return nil
}
