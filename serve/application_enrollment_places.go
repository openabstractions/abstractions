package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"unicode/utf8"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
)

const (
	enrollmentPlacesFile    = "enrollment-places.json"
	enrollmentPlacesProfile = "enrollment-places@1"
	enrollmentPlacesLimit   = 600 << 10
)

// enrollmentPlace is one app place's stored enrollment identity. It stays
// across accepted updates, a new Keep after Disconnect, and the person's Turn
// off and Turn on; removal drops it. KeptMs is when the identity was first
// kept. TurnedOffMs is set while the person has the app turned off: the row
// is held for Turn on and counts as no enrollment. Install is the install
// the app had at Turn off, set only beside TurnedOffMs.
type enrollmentPlace struct {
	Name        string `json:"name"`
	Account     string `json:"account"`
	Program     string `json:"program"`
	Identity    string `json:"identity"`
	KeptMs      int64  `json:"kept_ms"`
	TurnedOffMs int64  `json:"turned_off_ms,omitempty"`
	Install     string `json:"install,omitempty"`
}

// held reports whether the row is held by the person's Turn off.
func (p enrollmentPlace) held() bool { return p.TurnedOffMs > 0 }

type enrollmentPlacesData struct {
	Profile string            `json:"profile"`
	Places  []enrollmentPlace `json:"places"`
}

func enrollmentPlacesPath(dir string) string {
	return filepath.Join(dir, enrollmentPlacesFile)
}

func validEnrollmentPlace(p enrollmentPlace) bool {
	return providerName.MatchString(p.Name) && p.Account != "" && len(p.Account) <= 4096 &&
		identity.ValidSubjectProgram(p.Program) && oasetup.AgentHex(p.Identity, 24) && p.KeptMs > 0 &&
		p.TurnedOffMs >= 0 && len(p.Install) <= 256 && utf8.ValidString(p.Install) && (p.Install == "" || p.held())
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
	return p.Name == name && p.Account == account && oasetup.SamePrograms(p.Program, program)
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

// enrollmentPlaceVoid reports a row that names no live identity: the
// removal history is unreadable, or a removal of its name stands that is
// later than the row's Keep or, for a held row, later than its Turn off.
func enrollmentPlaceVoid(p enrollmentPlace, removed map[string]int64) bool {
	if removed == nil {
		return true
	}
	at, ok := removed[p.Name]
	if p.held() {
		return ok && p.TurnedOffMs < at
	}
	return ok && p.KeptMs <= at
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
// mark. A current mark owns its identity across updates and keeps the
// earlier Keep time of the row it continues. A held row stays as it is.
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
		if slices.ContainsFunc(kept, func(p enrollmentPlace) bool {
			return p.held() && sameEnrollmentPlace(p, name, m.Agent.Account, program)
		}) {
			continue
		}
		place := enrollmentPlace{Name: name, Account: m.Agent.Account, Program: program,
			Identity: m.agentEnrollmentIdentity(), KeptMs: m.agentEnrollmentKeptMs()}
		for _, p := range kept {
			if sameEnrollmentPlace(p, name, m.Agent.Account, program) && p.Identity == place.Identity && p.KeptMs < place.KeptMs {
				place.KeptMs = p.KeptMs
			}
		}
		kept = slices.DeleteFunc(kept, func(p enrollmentPlace) bool { return sameEnrollmentPlace(p, name, m.Agent.Account, program) })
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
		if sameEnrollmentPlace(p, name, account, program) && !p.held() && !enrollmentPlaceVoid(p, removed) {
			return p, true, nil
		}
	}
	return enrollmentPlace{}, false, nil
}

// placeTurnOn is a Turn on's decision about the image it enrolls, read
// before the press moved any pin: image reports that Rights accepts the
// image as the app the person approved, or that the press applies the Allow
// of a standing changed-program question; why names the failed check.
type placeTurnOn struct {
	image bool
	why   string
}

// rememberEnrollmentPlaceLocked returns the place row for name, account and
// program, creating it with identity and keptMs when absent (a void row is
// replaced). turnOn is the Turn on's decision when this enrollment is a Turn
// on, nil otherwise. The caller holds the directory lock.
func (d *applicationDirectory) rememberEnrollmentPlaceLocked(ctx context.Context, name, account, program, identityToken string, keptMs int64, turnOn *placeTurnOn) (enrollmentPlace, error) {
	return d.storeEnrollmentPlaceLocked(ctx, name, account, program, identityToken, keptMs, false, turnOn)
}

// storeEnrollmentPlaceLocked writes the place row of an enrollment. A Keep
// after disconnection inherits the place's saved identity. A row held by the
// person's Turn off is inherited only by a Turn on whose decision accepts the
// image and whose install is the one held; otherwise the new identity takes
// its place. Either way the name's held rows of this account go in the same
// edit, and a new identity logs the check that failed.
func (d *applicationDirectory) storeEnrollmentPlaceLocked(ctx context.Context, name, account, program, identityToken string, keptMs int64, currentMark bool, turnOn *placeTurnOn) (enrollmentPlace, error) {
	program = identity.NormalizeSubjectProgram(program)
	if !validEnrollmentPlace(enrollmentPlace{Name: name, Account: account, Program: program, Identity: identityToken, KeptMs: keptMs}) {
		return enrollmentPlace{}, errors.New("applications: invalid enrollment place")
	}
	removed := d.enrollmentPlaceRemovedAt(ctx)
	if enrollmentPlaceVoid(enrollmentPlace{Name: name, KeptMs: keptMs}, removed) {
		return enrollmentPlace{}, errors.New("applications: cannot establish Keep after removal")
	}
	install := ""
	if !currentMark {
		install = d.integrationInstallOf(name).Install
	}
	var found enrollmentPlace
	exists := false
	refused := ""
	err := rawcas.ChangeLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		exists, refused = false, ""
		var places []enrollmentPlace
		if current != nil {
			decoded, err := decodeEnrollmentPlaces(current)
			if err != nil {
				return nil, err
			}
			places = decoded
		}
		kept := make([]enrollmentPlace, 0, len(places))
		var heldRow *enrollmentPlace
		for _, p := range places {
			if enrollmentPlaceVoid(p, removed) {
				continue
			}
			if p.held() && p.Name == name && p.Account == account && !currentMark {
				if heldRow == nil && sameEnrollmentPlace(p, name, account, program) {
					heldRow = &p
				}
				continue
			}
			if sameEnrollmentPlace(p, name, account, program) {
				if !exists && !currentMark && !p.held() {
					found, exists = p, true
				}
				continue
			}
			kept = append(kept, p)
		}
		if !exists && heldRow != nil {
			switch {
			case turnOn == nil:
				refused = "the enrollment is no Turn on"
			case heldRow.Install != install:
				refused = "the install changed while the app was off"
			case !turnOn.image:
				refused = turnOn.why
			default:
				found, exists = *heldRow, true
				found.TurnedOffMs, found.Install = 0, ""
			}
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
	if refused != "" {
		log.Printf("applications: %s gets a new enrollment identity at Turn on because %s", name, refused)
	}
	return found, nil
}

// holdEnrollmentPlacesLocked marks the name's rows of this account held by
// the person's Turn off at turnedOffMs, with the app's install then. The
// caller holds the directory lock and has written the removal record.
func (d *applicationDirectory) holdEnrollmentPlacesLocked(ctx context.Context, name string, turnedOffMs int64, install string) error {
	if len(install) > 256 || !utf8.ValidString(install) {
		log.Printf("applications: the install of %s is not kept with its held enrollment place", name)
		install = ""
	}
	return rawcas.ChangeLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		if current == nil {
			return current, nil
		}
		places, err := decodeEnrollmentPlaces(current)
		if err != nil {
			return nil, err
		}
		changed := false
		for i, p := range places {
			if p.Account == d.owner && p.Name == name && !p.held() {
				places[i].TurnedOffMs, places[i].Install = turnedOffMs, install
				changed = true
			}
		}
		if !changed {
			return current, nil
		}
		return encodeEnrollmentPlaces(places)
	})
}

// releaseHeldEnrollmentPlacesLocked gives the name's rows held at
// turnedOffMs back to the app when its Turn off did not complete.
func (d *applicationDirectory) releaseHeldEnrollmentPlacesLocked(ctx context.Context, name string, turnedOffMs int64) error {
	return rawcas.ChangeLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		if current == nil {
			return current, nil
		}
		places, err := decodeEnrollmentPlaces(current)
		if err != nil {
			return nil, err
		}
		changed := false
		for i, p := range places {
			if p.Account == d.owner && p.Name == name && p.TurnedOffMs == turnedOffMs {
				places[i].TurnedOffMs, places[i].Install = 0, ""
				changed = true
			}
		}
		if !changed {
			return current, nil
		}
		return encodeEnrollmentPlaces(places)
	})
}

// dropHeldEnrollmentPlacesLocked drops this account's rows of name held by
// the person's Turn off, when the install they belong to is gone.
func (d *applicationDirectory) dropHeldEnrollmentPlacesLocked(ctx context.Context, name string) error {
	return rawcas.ChangeLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		if current == nil {
			return current, nil
		}
		places, err := decodeEnrollmentPlaces(current)
		if err != nil {
			return nil, err
		}
		kept := slices.DeleteFunc(slices.Clone(places), func(p enrollmentPlace) bool { return p.Account == d.owner && p.Name == name && p.held() })
		if len(kept) == len(places) {
			return current, nil
		}
		return encodeEnrollmentPlaces(kept)
	})
}

// removeEnrollmentPlacesLocked drops every row of name for this account,

// held rows included. Removal deletes the row in its locked edit, and a
// surviving older row is void by the removal's RemovedAt.
func (d *applicationDirectory) removeEnrollmentPlacesLocked(ctx context.Context, name string) error {
	return d.dropPlacesLocked(ctx, name, "")
}

// dropPlacesLocked drops this account's rows of name, and the rows at
// program that are not held by the person's Turn off.
func (d *applicationDirectory) dropPlacesLocked(ctx context.Context, name, program string) error {
	return rawcas.ChangeLimitContext(ctx, enrollmentPlacesPath(d.dir), enrollmentPlacesLimit, func(current []byte) ([]byte, error) {
		if current == nil {
			return current, nil
		}
		places, err := decodeEnrollmentPlaces(current)
		if err != nil {
			return nil, err
		}
		kept := make([]enrollmentPlace, 0, len(places))
		for _, p := range places {
			if p.Account == d.owner && (name != "" && p.Name == name || program != "" && !p.held() && oasetup.SamePrograms(p.Program, program)) {
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) == len(places) {
			return current, nil
		}
		return encodeEnrollmentPlaces(kept)
	})
}

// enrollmentPlacesForTests reads the file rows for assertions.
func enrollmentPlacesForTests(dir string) ([]enrollmentPlace, error) {
	raw, err := rawcas.ReadLimitContext(context.Background(), enrollmentPlacesPath(dir), enrollmentPlacesLimit)
	if err != nil || raw == nil {
		return nil, err
	}
	return decodeEnrollmentPlaces(raw)
}
