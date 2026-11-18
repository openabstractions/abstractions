package main

import (
	"path"
	"strings"

	"github.com/openabstractions/abstraction-download/go/archive"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// personOfferedDigests maps every file digest an installed package's offers
// or the core's recorded offers name to the file's name. Tests replace it.
var personOfferedDigests = product.OfferedDigests

// personFile is one stored file as the pages see it: its digest when its
// store hashed it, its locator in its store, and the format its store
// names.
type personFile struct{ digest, locator, format string }

// weightFormats are the formats of files that hold model weights.
var weightFormats = map[string]bool{"gguf": true, "safetensors": true, "onnx": true, "q4nx": true, "ggml": true}

// personOwnStore reports whether store is one of OpenAbstractions' own
// model stores: the folders Setup registers and the download archive.
func personOwnStore(store string) bool {
	return strings.HasPrefix(store, "oa-") || store == archive.StoreName
}

// personListsRecord reports whether the Models and Storage pages list a
// record of store. A record with no hashed digest is listed. A record with
// one is listed when one of its files holds model weights and it lies in
// one of OpenAbstractions' own stores or an offer names every hashed
// digest. Setup's own lookups read every record and never pass through
// here.
func personListsRecord(store string, files []personFile, offered map[string]string) bool {
	hashed, weights, named := false, false, true
	for _, file := range files {
		if file.digest == "" {
			continue
		}
		hashed = true
		name, ok := offered[file.digest]
		named = named && ok
		if weightFile(file.format, file.locator, name) {
			weights = true
		}
	}
	return !hashed || weights && (named || personOwnStore(store))
}

// weightFile reports whether a file holds model weights by the format its
// store names, else by its locator's or its offered name's extension. A
// GGML file is named .bin or .ggml.
func weightFile(format, locator, name string) bool {
	if format != "" {
		return weightFormats[strings.ToLower(format)]
	}
	for _, n := range []string{locator, name} {
		ext := strings.TrimPrefix(strings.ToLower(path.Ext(n)), ".")
		if weightFormats[ext] || ext == "bin" && strings.HasPrefix(strings.ToLower(path.Base(n)), "ggml") {
			return true
		}
	}
	return false
}
