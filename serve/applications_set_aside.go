package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// One unreadable application descriptor never fails the applications
// service (RECORDS-REPAIR-NOT-FAIL 3.12). descriptors.json is the directory's
// CAS file, so a descriptor is set aside by writing its bytes into an item of
// the set-aside folder beside the applications folder and rewriting
// descriptors.json without it (records_set_aside.go). A file that is no JSON
// object of descriptors is set aside whole and the directory starts empty.
// A set-aside descriptor grants nothing: no reader opens the set-aside folder.

const (
	descriptorsStoreName = "application descriptors"
	descriptorsItemFile  = "descriptors.json"
)

// repairLegacyDescriptors answers b's readable descriptors and, when any
// was not readable, the bytes to keep after setting the others aside.
// changed is false when b reads as it is.
func (d *applicationDirectory) repairLegacyDescriptors(b []byte, admit registryRepairAdmission) (map[string]wire.ApplicationDescriptor, []byte, bool, error) {
	if v, err := decodeLegacyApplications(b); err == nil {
		return v, b, false, nil
	}
	if err := admit.check(); err != nil {
		return nil, nil, false, err
	}
	kept := map[string]wire.ApplicationDescriptor{}
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil || raw == nil {
		if err := d.setAsideDescriptors("descriptor", "descriptors", b, "applications: invalid descriptors"); err != nil {
			return nil, nil, false, err
		}
		return kept, []byte("{}"), true, nil
	}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		var v wire.ApplicationDescriptor
		err := json.Unmarshal(raw[name], &v)
		if err == nil && (name != v.Name || !validApplicationDescriptor(v)) {
			err = errors.New("applications: invalid descriptor")
		}
		if err == nil && len(kept) >= 64 {
			err = errors.New("applications: descriptor capacity")
		}
		if err != nil {
			one, _ := json.Marshal(map[string]json.RawMessage{name: raw[name]})
			if err := d.setAsideDescriptors("descriptor", name, one, err.Error()); err != nil {
				return nil, nil, false, err
			}
			continue
		}
		kept[name] = v
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return nil, nil, false, err
	}
	return kept, out, true, nil
}

// setAsideDescriptors sets b aside as one item of kind: "descriptor" for one
// that does not read, which comes back once it does, or "descriptor-replaced"
// for one an applications@3 entry replaced, which never comes back.
func (d *applicationDirectory) setAsideDescriptors(kind, name string, b []byte, reason string) error {
	if _, err := setAsideItem(setAsideFolder(d.dir), setAsideMeta{Kind: kind, Name: name, Reason: reason}, map[string][]byte{descriptorsItemFile: b}, nil); err != nil {
		return err
	}
	d.setAside.note(descriptorsStoreName, name, reason, false)
	return nil
}

// repairDescriptorsAtOpen reads descriptors.json at the directory's open:
// it takes back each set-aside descriptor this version reads and sets aside
// each one it does not, then writes the file when either changed it.
func (d *applicationDirectory) repairDescriptorsAtOpen() error {
	descriptors, b, changed, err := d.repairLegacyDescriptors(d.base.Data, nil)
	if err != nil {
		return err
	}
	if d.restoreDescriptorsLocked(descriptors) {
		changed = true
	}
	if changed {
		if b, err = json.Marshal(descriptors); err != nil {
			return err
		}
		path := filepath.Join(d.dir, "descriptors.json")
		if err := d.store.Write(path, d.base, b); err != nil {
			return err
		}
		if d.base, err = d.store.Read(path); err != nil {
			return err
		}
	}
	d.descriptors = descriptors
	return nil
}

// restoreDescriptorsLocked adds each set-aside descriptor item whose every
// descriptor this version reads and whose names no current descriptor or
// applications@3 entry holds, and answers whether it added any.
func (d *applicationDirectory) restoreDescriptorsLocked(descriptors map[string]wire.ApplicationDescriptor) bool {
	items, metas := setAsideItems(setAsideFolder(d.dir))
	if len(items) == 0 {
		return false
	}
	// A name an applications@3 entry has, or one a set-aside applications@3
	// record keeps, stays with it.
	registrations := filepath.Join(filepath.Dir(d.dir), "applications-v3", "registrations")
	taken := registryLenientNames(filepath.Join(registrations, "index.json"))
	v3Items, v3Metas := setAsideItems(setAsideFolder(registrations))
	for i, item := range v3Items {
		for _, name := range v3Metas[i].HoldNames {
			taken[name] = true
		}
		maps.Copy(taken, registryLenientNames(filepath.Join(item, "index.json")))
	}
	restored := false
	for i, item := range items {
		if metas[i].Kind != "descriptor" {
			continue
		}
		b, err := readBounded(filepath.Join(item, descriptorsItemFile), 600<<10)
		if err != nil {
			continue
		}
		v, err := decodeLegacyApplications(b)
		if err != nil || len(v) == 0 || len(descriptors)+len(v) > 64 {
			continue
		}
		free := true
		for name := range v {
			if _, ok := descriptors[name]; ok || taken[name] {
				free = false
			}
		}
		if !free {
			continue
		}
		maps.Copy(descriptors, v)
		closeSetAsideItem(item, descriptorsItemFile)
		for _, name := range slices.Sorted(maps.Keys(v)) {
			d.setAside.note(descriptorsStoreName, name, "this version reads it", true)
		}
		restored = true
	}
	return restored
}

// registryLenientNames answers every entry name a registrations index names,
// read as far as plain JSON allows.
func registryLenientNames(path string) map[string]bool {
	out := map[string]bool{}
	b, err := readBounded(path, applicationV3IndexLimit)
	if errors.Is(err, os.ErrNotExist) || err != nil {
		return out
	}
	var probe struct {
		Entries map[string]json.RawMessage `json:"entries"`
	}
	if json.Unmarshal(b, &probe) != nil || probe.Entries == nil {
		var legacy map[string]json.RawMessage
		if json.Unmarshal(b, &legacy) != nil {
			return out
		}
		probe.Entries = legacy
	}
	for name := range probe.Entries {
		out[name] = true
	}
	return out
}
