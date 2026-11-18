package setup

import (
	"errors"
	"strings"
	"testing"
)

// OpenAbstractions builds no ComfyUI (owner, 2026-11-11): the release
// catalog's OA build component carries no pin and no PyTorch link, so no
// plan installs it, and a plan naming ComfyUI is blocked.
func TestTheReleaseInstallsNoComfyBuild(t *testing.T) {
	c := catalogForTarget("windows", "amd64")
	var comfy Component
	for _, component := range c.Components {
		if component.ID == "comfyui-app" {
			comfy = component
		}
	}
	if comfy.Artifact != nil || len(comfy.Dependencies) != 0 || len(comfy.DependencyVersions) != 0 || comfy.Pending == "" {
		t.Fatalf("ComfyUI build component: %+v", comfy)
	}
	plan := mustPlanOf(t, c, ComfyUI, Lemonade)
	if planHasPyTorch(plan) || plan.Preparable {
		t.Fatalf("a plan naming ComfyUI installs something: %+v", plan)
	}
	if c.Available(ComfyUI) {
		t.Fatal("the release offers the OA build of ComfyUI")
	}
	// The automatic driver waits for a dependency before the package that
	// needs it.
	comfy.Dependencies = []string{"pytorch-engine"}
	status := Status{CurrentCatalog: true, Plan: Plan{Preparable: true, Components: []PlannedComponent{
		{Component: comfy}, {Component: Component{ID: "pytorch-engine"}}}},
		Components: []ComponentStatus{{ID: "comfyui-app"}, {ID: "pytorch-engine"}}}
	status.Components[0].Effect.Phase, status.Components[1].Effect.Phase = Pending, Pending
	if got := status.NextAutomatic(); got != "pytorch-engine" {
		t.Fatalf("first automatic package %q", got)
	}
	status.Components[1].Effect.Phase = Installed
	if got := status.NextAutomatic(); got != "comfyui-app" {
		t.Fatalf("package after the component %q", got)
	}
}

// The person's own ComfyUI runs on any graphics card: the row is offered on
// every computer, and no plan is gated on the card for it.
func TestComfyIsOfferedOnEveryCard(t *testing.T) {
	c := catalogForTarget("windows", "amd64")
	old := machineGraphics
	t.Cleanup(func() { machineGraphics = old })
	for _, hardware := range [][]string{{`PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1`}, {`PCI\VEN_10DE&DEV_2684&SUBSYS_0`}, nil} {
		machineGraphics = func() ([]string, error) { return hardware, nil }
		if !c.Offered(ComfyUI) || !c.Offered(Lemonade) || !c.Offered(OpenCode) {
			t.Fatalf("offer on %v", hardware)
		}
		if plan := mustPlanOf(t, c, ComfyUI, Lemonade); strings.Contains(strings.Join(plan.Blockers, " "), "graphics") {
			t.Fatalf("plan on %v gated on the card: %v", hardware, plan.Blockers)
		}
	}
	machineGraphics = func() ([]string, error) { return nil, errors.New("unreadable") }
	if !c.Offered(ComfyUI) {
		t.Fatal("an unreadable card hid ComfyUI")
	}
}
