// Package journeyfixture owns the synthetic host state of test journeys.
package journeyfixture

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// NewCodexThread creates the stand-in host's own top-level session journal
// before it starts a helper. The new home belongs to this one fixture thread.
// Its session record cannot qualify a real vendor host.
func NewCodexThread(root string, at time.Time) (home, thread string, err error) {
	if !filepath.IsAbs(root) || at.UnixMilli() <= 0 || at.UnixMilli() >= 1<<48 {
		return "", "", errors.New("the Codex stand-in requires an owned work folder and valid creation time")
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		return "", "", err
	}
	var timestamp [8]byte
	binary.BigEndian.PutUint64(timestamp[:], uint64(at.UnixMilli()))
	copy(id[:6], timestamp[2:])
	id[6] = id[6]&0x0f | 0x70
	id[8] = id[8]&0x3f | 0x80
	h := hex.EncodeToString(id[:])
	thread = h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]

	home, err = os.MkdirTemp(root, "codex-stand-in-")
	if err != nil {
		return "", "", err
	}
	day := at.Local()
	folder := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", "", err
	}
	line, err := json.Marshal(map[string]any{"type": "session_meta",
		"payload": map[string]string{"id": thread, "source": "oa-journey-stand-in"}})
	if err != nil {
		return "", "", err
	}
	name := "rollout-" + day.Format("2006-01-02T15-04-05") + "-" + thread + ".jsonl"
	if err := os.WriteFile(filepath.Join(folder, name), append(line, '\n'), 0o600); err != nil {
		return "", "", err
	}
	return home, thread, nil
}
