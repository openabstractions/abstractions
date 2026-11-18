//go:build windows

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A video set the stable-diffusion.cpp package offers is three files. With
// two of them in the picture store, no app is offered the set and the
// runtime's records name the file it lacks. The person's Download fetches
// only that file, and the set is listed for video with no restart of the
// runtime.
func TestAnIncompleteVideoSetIsOfferedOnceItsLastFileArrives(t *testing.T) {
	b := newSdOfferBed(t)
	var mu sync.Mutex
	asked := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		body, ok := b.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			mu.Lock()
			asked[name]++
			mu.Unlock()
		}
		http.ServeContent(w, r, name, time.Unix(1, 0), bytes.NewReader(body))
	}))
	t.Cleanup(server.Close)
	var files []offerFile
	for _, role := range []string{"diffusion_model", "text_encoder", "vae"} {
		files = append(files, offerFile{role, "clip-" + role + ".safetensors", templateModelBytes(t, "the video "+role)})
	}
	b.offer(server, "clip-set", "Clip Set", []string{"video"}, files...)
	b.start()
	b.declarePictureSource(files[0], files[1])

	missing := files[2].name
	eventuallyInTest(t, "a record naming the missing file", func() bool {
		var logs, diagnostics strings.Builder
		if err := logsCommand([]string{"--endpoint", b.options.endpoint, "--timeout", testWaitFlag(t)}, &logs, &diagnostics); err != nil {
			return false
		}
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "clip-set is not offered") && strings.Contains(line, missing) {
				return true
			}
		}
		return false
	})
	if _, ok := b.listed("video", "clip-set"); ok {
		t.Fatal("the incomplete set is offered for video")
	}

	b.download("clip-set")
	eventuallyInTest(t, "clip-set in the video list", func() bool {
		_, ok := b.listed("video", "clip-set")
		return ok
	})
	mu.Lock()
	defer mu.Unlock()
	if asked[files[0].name]+asked[files[1].name] != 0 || asked[missing] == 0 {
		t.Fatalf("the Download fetched %v; want %s alone", asked, missing)
	}
}
