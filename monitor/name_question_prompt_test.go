package main

import (
	"strings"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// The name question a program that is not registered asks names it by its
// file stem, in the popup and in every sentence that repeats it.
func TestNameQuestionNamesAnUnregisteredProgramByItsStem(t *testing.T) {
	program := nativePresenterProgram("comfyui-openabstractions", "comfyui-connector.exe")
	record := firstUseFixture("name", program, grants.ApplicationReceiveAction, "app:comfyui")
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: program, Action: grants.ApplicationReceiveAction, Resource: "app:comfyui"}}}
	names := newProgramTitler(nil)
	view := trayQuestionViewForContent(record, trayPublisher{}.forPrompt(names), permission, "", nil)
	visible := map[string]string{"heading": view.Instruction, "content": view.Content}
	if view.Permission != nil {
		visible["requester"], visible["question"] = view.Permission.Requester, view.Permission.Question
	}
	visible["sentence"] = firstUseSentence(trayPublisher{}.forPrompt(names), program, grants.ApplicationReceiveAction, "app:comfyui")
	for where, text := range visible {
		if strings.Contains(text, "(not registered)") {
			t.Fatalf("the %s shows %q", where, text)
		}
	}
	if !strings.Contains(view.Instruction, "comfyui-connector") {
		t.Fatalf("the heading %q does not name the program by its stem", view.Instruction)
	}
}
