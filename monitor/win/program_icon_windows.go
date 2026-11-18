package win

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
)

// ProgramIconPNG is a program's own icon as Windows shows it, size pixels
// square, encoded as PNG. It reads the icon through the same extraction the
// question windows use (programIcon): only a path
// identity.LocalPath accepts, read as data, within permissionIconDeadline. It
// returns nil when the program carries no icon.
func ProgramIconPNG(program string, size int) []byte {
	if size > 256 {
		return nil
	}
	icon := programIcon(program, size)
	if icon == 0 {
		return nil
	}
	defer permissionDestroyIcon.Call(icon)
	img := iconImage(icon, size)
	if img == nil {
		return nil
	}
	var out bytes.Buffer
	if png.Encode(&out, img) != nil {
		return nil
	}
	return out.Bytes()
}

// iconImage draws icon into a 32-bit top-down bitmap and reads its pixels.
// An icon without an alpha channel takes its transparency from its mask.
func iconImage(icon uintptr, size int) *image.NRGBA {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	color32 := iconPixels(icon, size, 3) // DI_NORMAL
	if color32 == nil {
		return nil
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	alpha := false
	for i := 3; i < len(color32); i += 4 {
		if color32[i] != 0 {
			alpha = true
			break
		}
	}
	var mask []byte
	if !alpha {
		mask = iconPixels(icon, size, 1) // DI_MASK
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			i := (y*size + x) * 4
			b, g, r, a := color32[i], color32[i+1], color32[i+2], color32[i+3]
			if !alpha {
				a = 255
				if mask != nil && mask[i] != 0 {
					a = 0
				}
			}
			if a != 0 && a != 255 {
				// The bitmap holds premultiplied colour.
				r, g, b = byte(int(r)*255/int(a)), byte(int(g)*255/int(a)), byte(int(b)*255/int(a))
			}
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
		}
	}
	return img
}

// iconPixels draws icon with DrawIconEx flags into a zeroed 32-bit bitmap
// and returns a copy of its BGRA bytes.
func iconPixels(icon uintptr, size int, flags uintptr) []byte {
	screen, _, _ := permissionGetDC.Call(0)
	if screen == 0 {
		return nil
	}
	defer permissionReleaseDC.Call(0, screen)
	memory, _, _ := iconCreateDC.Call(screen)
	if memory == 0 {
		return nil
	}
	defer iconDeleteDC.Call(memory)
	header := struct {
		Size                  uint32
		Width, Height         int32
		Planes, BitCount      uint16
		Compression, SizeImg  uint32
		XPels, YPels          int32
		ClrUsed, ClrImportant uint32
	}{Width: int32(size), Height: -int32(size), Planes: 1, BitCount: 32}
	header.Size = uint32(unsafe.Sizeof(header))
	var bits unsafe.Pointer
	bitmap, _, _ := iconCreateDIB.Call(screen, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 || bits == nil {
		return nil
	}
	defer permissionDeleteObject.Call(bitmap)
	old, _, _ := permissionSelectObject.Call(memory, bitmap)
	defer permissionSelectObject.Call(memory, old)
	if ok, _, _ := permissionDrawIcon.Call(memory, 0, 0, icon, uintptr(size), uintptr(size), 0, 0, flags); ok == 0 {
		return nil
	}
	iconGdiFlush.Call()
	return append([]byte(nil), unsafe.Slice((*byte)(bits), size*size*4)...)
}

var (
	iconCreateDC  = gdi32.NewProc("CreateCompatibleDC")
	iconDeleteDC  = gdi32.NewProc("DeleteDC")
	iconCreateDIB = gdi32.NewProc("CreateDIBSection")
	iconGdiFlush  = gdi32.NewProc("GdiFlush")

	// The question windows, which the Panel program is built without, use these too.
	permissionExtractIcon  = shell32.NewProc("SHDefExtractIconW")
	permissionDrawIcon     = user32.NewProc("DrawIconEx")
	permissionDestroyIcon  = user32.NewProc("DestroyIcon")
	permissionGetDC        = user32.NewProc("GetDC")
	permissionReleaseDC    = user32.NewProc("ReleaseDC")
	permissionSelectObject = gdi32.NewProc("SelectObject")
	permissionDeleteObject = gdi32.NewProc("DeleteObject")
)

// permissionIconDeadline bounds how long the dialog waits for the requester's
// icon before it shows the generic one.
const permissionIconDeadline = 750 * time.Millisecond

// permissionExtract reads one icon resource from a local file; tests count
// its calls.
var permissionExtract = extractPermissionIcon

// programIcon is a program's own icon at size pixels, or 0. It is the one
// read of a program's icon for the question windows and the Panel's app
// pages (ProgramIconPNG). Only a path identity.LocalPath accepts is read.
func programIcon(program string, size int) uintptr {
	if program == "" || size <= 0 || identity.LocalPath(program) != nil {
		return 0
	}
	return permissionExtractWithin(program, size, permissionIconDeadline)
}

// permissionExtractWithin runs permissionExtract on its own thread and gives
// up after wait; an icon that arrives later is destroyed. The extractor is
// read before the thread starts, so a late thread never reads the variable.
func permissionExtractWithin(path string, size int, wait time.Duration) uintptr {
	done := make(chan uintptr, 1)
	extract := permissionExtract
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		done <- extract(path, size)
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case icon := <-done:
		return icon
	case <-timer.C:
		go func() {
			if late := <-done; late != 0 {
				permissionDestroyIcon.Call(late)
			}
		}()
		return 0
	}
}

func extractPermissionIcon(program string, size int) uintptr {
	path, err := syscall.UTF16FromString(program)
	if err != nil {
		return 0
	}
	var icon uintptr
	// SHDefExtractIconW(path, index 0, flags 0, large, no small, large size).
	hr, _, _ := permissionExtractIcon.Call(uintptr(unsafe.Pointer(&path[0])), 0, 0, uintptr(unsafe.Pointer(&icon)), 0, uintptr(size&0xffff))
	if hr != 0 && icon != 0 {
		permissionDestroyIcon.Call(icon)
		icon = 0
	}
	return icon
}
