package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"sort"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
)

const (
	enrollmentPlacesFile    = "enrollment-places.json"
	enrollmentPlacesProfile = "enrollment-places@1"
	enrollmentPlacesLimit   = 600 << 10
)

// enrollmentPlace is one app place's stored enrollment identity. It stays
// across accepted updates and a new Keep after Disconnect, and removal drops
// it. KeptMs is when the identity was first kept.
type enrollmentPlace struct {
	Name     string `json:"name"`
	Account  string `json:"account"`
	Program  string `json:"program"`
	Identity string `json:"identity"`
	KeptMs   int64  `json:"kept_ms"`
}

type enrollmentPlacesData struct {
	Profile string            `json:"profile"`
	Places  []enrollmentPlace `json:"places"`
}

func enrollmentPlacesPath(dir string) string {
	return filepath.Join(dir, enrollmentPlacesFile)
}

func validEnrollmentPlace(p enrollmentPlace) bool {
	return providerName.MatchString(p.Name) && p.Account != "" && len(p.Account) <= 4096 &&
		identity.ValidSubjectProgram(p.Program) && agentHex(p.Identity, 24) && p.KeptMs > 0
}

func decodeEnrollmentPlaces(raw []byte) ([]enrollmentPlace, error) {
	var data enrollmentPlacesData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if data.Profile != enrollmentPlacesProfile || data.Places == nil || len(data.Places) > 64 {
		return nil, errors.New("applications: invalid enrollment places")
	}
	seen := map[string]bool{}
	for _, p := range data.Places {
		if !validEnrollmentPlace(p) {
			return nil, errors.New("applications: invalid enrollment place")
		}
		key := p.Name + "\x00" + p.Account + "\x00" + p.Program
		if seen[key] {
			return nil, errors.New("applications: repeated enrollment place")
		}
		seen[key] = true
	}
	return data.Places, nil
}

func encodeEnrollmentPlaces(places []enrollmentPlace) ([]byte, error) {
	if places == nil {
		places = []enrollmentPlace{}
	}
	return json.Marshal(enrollmentPlacesData{Profile: enrollmentPlacesProfile, Places: places})
}

func sameEnrollmentPlace(p enrollmentPlace, name, account, program string) bool {
	return p.Name == name && p.Account == account && samePrograms(p.Program, program)
}

// enrollmentPlaceRemovedAt reads the latest RemovedAt of name from the
// registration removal records. A nil map means history could not be verified.
func (d *applicationDirectory) enrollmentPlaceRemovedAt(ctx context.Context) map[string]int64 {
	out := map[string]int64{}
	path := filepath.Join(filepath.Dir(d.dir), "applications-v3", applicationRemovalsFile)
	raw, err := rawcas.ReadLimitContext(ctx, path, applicationRemovalsLimit)
	if err == nil && raw == nil {
		return out
	}
	var records applicationRemovals
	if err == nil {
		records, err = decodeApplicationRemovals(raw)
	}
	if err != nil {
		log.Printf("applications: enrollment identity unavailable because removal history could not be read: %v", err)
		return nil
	}
	for _, record := range records.Removals {
		if record.Application == "" || record.RemovedAt.IsZero() {
			continue
		}
		if at := record.RemovedAt.UnixMilli(); at > out[record.Application] {
			out[record.Application] = at
		}
	}
	return out
}

func enrollmentPlaceVoid(p enrollmentPlace, removed map[string]int64) bool {
	at, ok := removed[p.Name]
	return removed == nil || ok && p.KeptMs <= at
}

func sortEnrollmentPlaces(places []enrollmentPlace) {
	sort.Slice(places, func(i, j int) bool {
		if places[i].Name != places[j].Name {
			return places[i].Name < places[j].Name
		}
		if places[i].Account != places[j].Account {
			return places[i].Account < places[j].Account
		}
		return places[i].Program < places[j].Program
	})
}

// mergeEnrollmentPlaces drops void rows and seeds a row for each enrolled
// mark. A current mark owns its identity across updates.
func mergeEnrollmentPlaces(existing []enrollmentPlace, marks map[string]selfMark, removed map[string]int64) ([]enrollmentPlace, bool) {
	kept := make([]enrollmentPlace, 0, len(existing))
	for _, p := range existing {
		if enrollmentPlaceVoid(p, removed) {
			continue
		}
		kept = append(kept, p)
	}
	changed := len(kept) != len(existing)
	names := make([]string, 0, len(marks))
	for name := range marks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		m := marks[name]
		if m.Kind != "agent" || m.Agent == nil || m.Agent.State != "enrolled" || m.Agent.Activation != nil || m.Removing {
			continue
		}
		program := identity.NormalizeSubjectProgram(m.Program)
		if !identity.ValidSubjectProgram(program) {
			continue
		}
		kept = slices.DeleteFunc(kept, func(p enrollmentPlace) bool { return sameEnrollmentPlace(p, name, m.Agent.Account, program) })
		place := enrollmentPlace{Name: name, Account: m.Agent.Account, Program: program,
			Identity: m.agentEnrollmentIdentity(), KeptMs: m.agentEnrollmentKeptMs()}
		if !validEnrollmentPlace(place) || enrollmentPlaceVoid(place, removed) {
			continue
		}
		kept = append(kept, place)
	}
	sortEnrollmentPlaces(kept)
	if len(kept) != len(existing) {
		changed = true
	} else {
		for i := range kept {
			if kept[i] != existing[i] {
				changed = true
				break
			}
		}
	}
	return kept, changed
}

// seedEnrollmentPlacesAtOpen builds the place records from current
// enrollments when the file is missing or damaged, and adds rows for current
// enrollments a valid file lacks. The runtime starts either way and logs one
// line when it rebuilt the file.
func (d *applicationDirectory) seedEnrollmentPlacesAtOpen() {
	ctx := context.Background()
	removed := d.enrollmentPlaceRemovedAt(ctx)
	reason := ""
	changed := false
	path := enrollmentPlacesPath(d.dir)
	err := rawcas.ChangeLimitContext(ctx, path, enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		var existing []enrollmentPlace
		if current == nil {
			reason = "missing"
		} else if rows, err := decodeEnrollmentPlaces(current); err != nil {
			reason = "damaged"
		} else {
			existing = rows
		}
		next, differs := mergeEnrollmentPlaces(existing, d.unconfirmed, removed)
		if reason == "" && !differs {
			return current, nil
		}
		changed = true
		return encodeEnrollmentPlaces(next)
	})
	if err != nil {
		log.Printf("applications: enrollment places not rebuilt: %v", err)
		return
	}
	if changed {
		if reason != "" {
			log.Printf("applications: enrollment places rebuilt from current enrollments (%s)", reason)
		} else {
			log.Printf("applications: enrollment places seeded from current enrollments")
		}
	}
}

func (d *applicationDirectory) readEnrollmentPlaces(ctx context.Context) ([]enrollmentPlace, error) {
	raw, err := rawcas.ReadLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit)
	if err != nil || raw == nil {
		if raw == nil {
			return nil, nil
		}
		return nil, err
	}
	return decodeEnrollmentPlaces(raw)
}

// enrollmentPlaceFor returns the valid (not void) place row for name, account
// and program.
func (d *applicationDirectory) enrollmentPlaceFor(ctx context.Context, name, account, program string) (enrollmentPlace, bool, error) {
	places, err := d.readEnrollmentPlaces(ctx)
	if err != nil {
		return enrollmentPlace{}, false, err
	}
	removed := d.enrollmentPlaceRemovedAt(ctx)
	for _, p := range places {
		if sameEnrollmentPlace(p, name, account, program) && !enrollmentPlaceVoid(p, removed) {
			return p, true, nil
		}
	}
	return enrollmentPlace{}, false, nil
}

// rememberEnrollmentPlaceLocked returns the place row for name, account and
// program, creating it with identity and keptMs when absent (a void row is
// replaced). The caller holds the directory lock.
func (d *applicationDirectory) rememberEnrollmentPlaceLocked(ctx context.Context, name, account, program, identityToken string, keptMs int64) (enrollmentPlace, error) {
	return d.storeEnrollmentPlaceLocked(ctx, name, account, program, identityToken, keptMs, false)
}

// Only a Keep after disconnection can inherit a saved identity.
func (d *applicationDirectory) storeEnrollmentPlaceLocked(ctx context.Context, name, account, program, identityToken string, keptMs int64, currentMark bool) (enrollmentPlace, error) {
	program = identity.NormalizeSubjectProgram(program)
	if !validEnrollmentPlace(enrollmentPlace{Name: name, Account: account, Program: program, Identity: identityToken, KeptMs: keptMs}) {
		return enrollmentPlace{}, errors.New("applications: invalid enrollment place")
	}
	removed := d.enrollmentPlaceRemovedAt(ctx)
	if enrollmentPlaceVoid(enrollmentPlace{Name: name, KeptMs: keptMs}, removed) {
		return enrollmentPlace{}, errors.New("applications: cannot establish Keep after removal")
	}
	var found enrollmentPlace
	exists := false
	err := rawcas.ChangeLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		exists = false
		var places []enrollmentPlace
		if current != nil {
			decoded, err := decodeEnrollmentPlaces(current)
			if err != nil {
				return nil, err
			}
			places = decoded
		}
		kept := make([]enrollmentPlace, 0, len(places))
		for _, p := range places {
			if enrollmentPlaceVoid(p, removed) {
				continue
			}
			if sameEnrollmentPlace(p, name, account, program) {
				if !exists && !currentMark {
					found, exists = p, true
				}
				continue
			}
			kept = append(kept, p)
		}
		if exists {
			kept = append(kept, found)
			sortEnrollmentPlaces(kept)
			return encodeEnrollmentPlaces(kept)
		}
		if len(kept) >= 64 {
			return nil, errors.New("applications: enrollment places full")
		}
		found = enrollmentPlace{Name: name, Account: account, Program: program, Identity: identityToken, KeptMs: keptMs}
		exists = true
		kept = append(kept, found)
		sortEnrollmentPlaces(kept)
		return encodeEnrollmentPlaces(kept)
	})
	if err != nil {
		return enrollmentPlace{}, err
	}
	return found, nil
}

// removeEnrollmentPlacesLocked drops every row of name for this account.
// Removal deletes the row in its locked edit, and a surviving older row is
// void by the removal's RemovedAt.
func (d *applicationDirectory) removeEnrollmentPlacesLocked(ctx context.Context, name string) error {
	return d.dropPlacesLocked(ctx, name, "")
}
func (d *applicationDirectory) dropPlacesLocked(ctx context.Context, name, program string) error {
	removed := false
	err := rawcas.ChangeLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		if current == nil {
			return current, nil
		}
		places, err := decodeEnrollmentPlaces(current)
		if err != nil {
			return nil, err
		}
		kept := make([]enrollmentPlace, 0, len(places))
		for _, p := range places {
			if p.Account == d.owner && (p.Name == name || program != "" && samePrograms(p.Program, program)) {
				removed = true
				continue
			}
			kept = append(kept, p)
		}
		if !removed {
			return current, nil
		}
		if len(kept) == len(places) {
			return current, nil
		}
		return encodeEnrollmentPlaces(kept)
	})
	if err != nil {
		return err
	}
	return nil
}

// enrollmentPlacesForTests reads the file rows for assertions.
func enrollmentPlacesForTests(dir string) ([]enrollmentPlace, error) {
	raw, err := rawcas.ReadLimitContext(context.Background(), enrollmentPlacesPath(dir), enrollmentPlacesLimit)
	if err != nil || raw == nil {
		return nil, err
	}
	return decodeEnrollmentPlaces(raw)
}
