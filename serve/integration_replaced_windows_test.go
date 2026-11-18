//go:build windows

package main

import (
	"errors"
	"os"
	"testing"
)

// A new file at a registered helper's place in a machine folder that others
// can write is not followed: the registration stays as it was.
func TestAReplacedHelperInAWritableMachineFolderIsNotFollowed(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	run.d.discoverIntegrations(run.ctx)
	_, before, ok := run.entry()
	if !ok {
		t.Fatal("the installed helper is not registered")
	}
	if err := os.Rename(run.program, run.program+".old"); err != nil {
		t.Fatal(err)
	}
	writeUnsignedImage(t, run.program, "ComfyUI", true)
	integrationMachineCheck = func(string) error { return errors.New("others can write the folder") }
	run.d.discoverIntegrations(run.ctx)
	_, after, ok := run.entry()
	if !ok {
		t.Fatal("the registration went away")
	}
	if after.Source.FileKey != before.Source.FileKey || after.Image != before.Image {
		t.Fatalf("the new file in a writable folder was registered: %+v -> %+v", before.Source, after.Source)
	}
}
