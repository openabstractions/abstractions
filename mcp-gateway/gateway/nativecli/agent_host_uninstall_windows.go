//go:build windows

package nativecli

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// hostUninstallEntry reports whether the account's uninstall entries hold
// key; tests replace it.
var hostUninstallEntry = func(key string) bool {
	if key == "" || strings.ContainsAny(key, `\/`) {
		return false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Uninstall\`+key, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	k.Close()
	return true
}
