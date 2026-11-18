package main

import (
	"testing"

	"github.com/openabstractions/abstraction-inference/go/inputprofile"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The runtime hands the storage writer's verified head (WriteCall.Head, at
// most storage HeadBytes) to inference's input classification, which reads
// up to inputprofile HeadBytes. Both name one bound, and a smaller storage
// head would leave an upload unclassified (architect ruling 2026-11-23,
// vocabulary renames item 6).
func TestInputHeadBoundIsTheStorageWritersHead(t *testing.T) {
	if inputprofile.HeadBytes != storageservice.HeadBytes {
		t.Fatalf("inputprofile reads %d head bytes, the storage writer keeps %d", inputprofile.HeadBytes, storageservice.HeadBytes)
	}
}
