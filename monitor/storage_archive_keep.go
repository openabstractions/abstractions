package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	contentdigest "github.com/openabstractions/abstraction-storage/go/digest"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The Storage page keeps OA's model files in the download archive (ruling
// m-2): Copy to archive, and Remove from this PC, which checks the whole
// archive copy first. The runtime does both over the private Storage protocol
// OA/storage-archive-keep@1; the Panel sends a model's digest to read or
// copy and its removal ticket to remove.

// storageArchiveKeepSend sends one request; tests replace it.
var storageArchiveKeepSend = func(ctx context.Context, request storageservice.ArchiveKeepRequest) (storageservice.ArchiveKeepReply, error) {
	transport, err := storageRemovalInventoryTransport(ctx)
	if err != nil {
		return storageservice.ArchiveKeepReply{}, err
	}
	return storageservice.ArchiveKeep(ctx, transport.WithDefaults(0, 16<<10), request)
}

// storageArchive answers POST {"action": "read"|"copy", "digest": ...,
// "seen": ...} and {"action": "remove", "target": <removal ticket>}. A read
// with seen waits for a change within the runtime's call bound, so the call
// takes the request's own lifetime.
func (p *servicePanel) storageArchive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	// The removal is destructive: the key travels in the in-window header,
	// as /storage/remove requires.
	if r.Header.Get("X-Panel-Key") == "" {
		http.Error(w, "panel key header required", http.StatusForbidden)
		return
	}
	var request storageservice.ArchiveKeepRequest
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if err := d.Decode(&request); err != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		http.Error(w, "one model and action are required", http.StatusBadRequest)
		return
	}
	switch request.Action {
	case storageservice.ArchiveKeepRead, storageservice.ArchiveKeepCopy:
		if !contentdigest.Valid(request.Digest) || request.Target != "" {
			http.Error(w, "one model and action are required", http.StatusBadRequest)
			return
		}
	case storageservice.ArchiveKeepRemove:
		if _, ok := storageservice.RemovalTicketDigest(request.Target); !ok || request.Digest != "" || request.Seen != "" {
			http.Error(w, "one model and action are required", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "one model and action are required", http.StatusBadRequest)
		return
	}
	reply, err := storageArchiveKeepSend(r.Context(), request)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, reply)
}
