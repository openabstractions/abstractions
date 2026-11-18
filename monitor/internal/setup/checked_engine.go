package setup

import (
	"errors"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The checked engine is the Setup engine whose package declaration names
// the "provider-registration" readiness check (product.EngineInstall). Its
// package receipt alone does not show it installed. Setup counts it
// installed once its provider's registration is ready, and its steps refuse
// while that check fails.
var (
	checkedEngineProvider, _ = product.SetupReadinessChecked()
	checkedEngine            = product.SetupEngine(checkedEngineProvider)
	// checkedEngineApp is the engine's Setup choice ID.
	checkedEngineApp = AppID(checkedEngine.Install.Feature)
	// checkedEngineComponent is the engine package's component ID.
	checkedEngineComponent = checkedEngine.Component
	checkedEngineTitle, _  = product.EngineTitle(checkedEngineProvider)

	errCheckedEngineOff          = errors.New(checkedEngineTitle + " isn't ready.")
	errCheckedEnginePreEffectOff = errors.New(checkedEngineTitle + " can't be installed or checked in this version. Nothing was changed.")
)

// isCheckedEngine reports whether a component is the checked engine's package.
func isCheckedEngine(componentID string) bool {
	return componentID != "" && componentID == checkedEngineComponent
}

// CheckedEngine is the checked engine's Setup choice ID, package component
// and the title a person reads it by; all empty when no engine package
// declares a readiness check.
func CheckedEngine() (app AppID, component, title string) {
	return checkedEngineApp, checkedEngineComponent, checkedEngineTitle
}
