package setup

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// modelJournalLimit bounds how much of a model journal is read to find the
// plan ID it records.
const modelJournalLimit = 1 << 20

// recordedModelJournal is the model journal beside Setup's plan journal that
// records planID, whatever its file name, or "" when none does. A journal
// that cannot be read writes a log line and is passed over.
func recordedModelJournal(dir, planID string) string {
	name, _ := findModelJournal(dir, planID)
	return name
}

// errModelJournalsUnavailable reports that no readable model journal records
// a plan and at least one model journal could not be read at that moment.
var errModelJournalsUnavailable = errors.New("a model journal is unavailable")

// findModelJournal is recordedModelJournal with the reason it found none:
// errModelJournalsUnavailable when a journal it could not read may be the one.
func findModelJournal(dir, planID string) (string, error) {
	if planID == "" {
		return "", nil
	}
	names, err := filepath.Glob(filepath.Join(dir, "model*.json"))
	if err != nil {
		return "", errModelJournalsUnavailable
	}
	sort.Strings(names)
	var unread error
	for _, name := range names {
		if strings.Contains(filepath.Base(name), ".json.") {
			continue
		}
		recorded, err := readJournalPlanID(name)
		if err != nil {
			slog.Warn("the model journal {base} could not be read for its plan: {cause}", "component", "setup", "base", filepath.Base(name), "cause", err)
			unread = errModelJournalsUnavailable
			continue
		}
		if recorded == planID {
			return name, nil
		}
	}
	return "", unread
}

// readJournalPlanID is the plan ID the model journal at path records.
func readJournalPlanID(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, modelJournalLimit))
	if err != nil {
		return "", err
	}
	return journalPlanID(raw), nil
}
