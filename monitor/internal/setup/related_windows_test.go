//go:build windows

package setup

import (
	"context"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// TestRelatedProductsEnumeratesOnOneThread runs the OA core's related-product
// enumeration against Windows Installer while every scheduler slot is busy and
// yields after the first answer. An enumeration free to move resumes on another
// thread, where Windows Installer answers index 1 with error 87.
func TestRelatedProductsEnumeratesOnOneThread(t *testing.T) {
	real := relatedProductAt
	t.Cleanup(func() { relatedProductAt = real })
	upgrade, _ := windows.UTF16PtrFromString(oaUpgradeCode)
	var first [39]uint16
	if real(upgrade, 0, &first[0]) != msiSuccess {
		t.Skip("no OpenAbstractions product is registered with Windows Installer here")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for range 2 * runtime.GOMAXPROCS(0) {
		go func() {
			for ctx.Err() == nil {
			}
		}()
	}
	var threads []uint32
	relatedProductAt = func(upgrade *uint16, index uint32, code *uint16) uintptr {
		threads = append(threads, windows.GetCurrentThreadId())
		result := real(upgrade, index, code)
		if index == 0 {
			// Yield until the scheduler resumes this goroutine on another
			// thread, as a busy process does between two calls.
			for range 100 {
				runtime.Gosched()
				if windows.GetCurrentThreadId() != threads[0] {
					break
				}
			}
		}
		return result
	}
	products, err := relatedProducts(oaUpgradeCode)
	cancel()
	if err != nil || len(products) == 0 || products[0] != windows.UTF16ToString(first[:]) {
		t.Fatalf("products=%v err=%v threads=%v", products, err, threads)
	}
	for _, thread := range threads {
		if thread != threads[0] {
			t.Fatalf("enumeration moved threads: %v", threads)
		}
	}
}
