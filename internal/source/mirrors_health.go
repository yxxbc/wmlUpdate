package source

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	mirrorHealthSchemaVersion = 1
	mirrorHealthMaxEntries    = 64
	mirrorHealthMaxBytes      = 1 << 20
	mirrorHealthFileName      = "mirror-health.json"
)

type mirrorHealthEntry struct {
	Label         string    `json:"label,omitempty"`
	Score         int       `json:"score"`
	Failures      int       `json:"failures"`
	CooldownUntil time.Time `json:"cooldown_until,omitempty"`
	LastSuccess   time.Time `json:"last_success,omitempty"`
	LastFailure   time.Time `json:"last_failure,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

type mirrorHealthFile struct {
	SchemaVersion int                          `json:"schema_version"`
	Mirrors       map[string]mirrorHealthEntry `json:"mirrors"`
}

// mirrorHealthStore persists bounded health state under the metadata cache.
// It is best-effort: a read-only or unavailable cache must never fail an update
// check. It contains hashed endpoint identities and host labels, never URLs,
// headers or tokens.
type mirrorHealthStore struct {
	path string

	mu     sync.Mutex
	loaded bool
	data   mirrorHealthFile
}

func newMirrorHealthStore(cacheDir string) *mirrorHealthStore {
	s := &mirrorHealthStore{
		data: mirrorHealthFile{SchemaVersion: mirrorHealthSchemaVersion, Mirrors: map[string]mirrorHealthEntry{}},
	}
	if cacheDir != "" {
		s.path = filepath.Join(cacheDir, mirrorHealthFileName)
	}
	return s
}

func initialMirrorHealth() mirrorHealthEntry {
	return mirrorHealthEntry{Score: mirrorInitialScore}
}

func normalizeMirrorHealth(e mirrorHealthEntry) mirrorHealthEntry {
	if e.Score < 0 {
		e.Score = 0
	}
	if e.Score > mirrorInitialScore {
		e.Score = mirrorInitialScore
	}
	if e.Failures < 0 {
		e.Failures = 0
	}
	return e
}

func (s *mirrorHealthStore) loadLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.path == "" {
		return
	}
	f, err := os.Open(s.path)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > mirrorHealthMaxBytes {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, mirrorHealthMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > mirrorHealthMaxBytes {
		return
	}
	var file mirrorHealthFile
	if err := json.Unmarshal(data, &file); err != nil {
		return
	}
	if file.SchemaVersion != mirrorHealthSchemaVersion || file.Mirrors == nil {
		return
	}
	for key, entry := range file.Mirrors {
		if key == "" {
			continue
		}
		s.data.Mirrors[key] = normalizeMirrorHealth(entry)
	}
	s.pruneLocked()
}

func (s *mirrorHealthStore) snapshot(entries []mirrorEntry) map[string]mirrorHealthEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	out := make(map[string]mirrorHealthEntry, len(entries))
	for _, entry := range entries {
		state, ok := s.data.Mirrors[entry.key]
		if !ok {
			state = initialMirrorHealth()
		}
		out[entry.key] = state
	}
	return out
}

func (s *mirrorHealthStore) recordSuccess(key, label string, now time.Time) {
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	entry, ok := s.data.Mirrors[key]
	if !ok {
		entry = initialMirrorHealth()
	}
	entry.Label = label
	entry.Score += mirrorSuccessReward
	if entry.Score > mirrorInitialScore {
		entry.Score = mirrorInitialScore
	}
	entry.Failures = 0
	entry.CooldownUntil = time.Time{}
	entry.LastSuccess = now
	entry.UpdatedAt = now
	s.data.Mirrors[key] = entry
	s.pruneLocked()
	s.saveLocked()
}

func (s *mirrorHealthStore) recordFailure(key, label string, now time.Time, threshold int, cooldown time.Duration) {
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	entry, ok := s.data.Mirrors[key]
	if !ok {
		entry = initialMirrorHealth()
	}
	entry.Label = label
	entry.Score -= mirrorFailurePenalty
	if entry.Score < 0 {
		entry.Score = 0
	}
	entry.Failures++
	entry.LastFailure = now
	entry.UpdatedAt = now
	if threshold > 0 && (entry.Failures >= threshold || entry.Score == 0) {
		entry.CooldownUntil = now.Add(cooldown)
	}
	s.data.Mirrors[key] = entry
	s.pruneLocked()
	s.saveLocked()
}

func (s *mirrorHealthStore) pruneLocked() {
	if len(s.data.Mirrors) <= mirrorHealthMaxEntries {
		return
	}
	type item struct {
		key string
		at  time.Time
	}
	items := make([]item, 0, len(s.data.Mirrors))
	for key, entry := range s.data.Mirrors {
		items = append(items, item{key: key, at: entry.UpdatedAt})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].at.Equal(items[j].at) {
			return items[i].at.After(items[j].at)
		}
		return items[i].key < items[j].key
	})
	for _, old := range items[mirrorHealthMaxEntries:] {
		delete(s.data.Mirrors, old.key)
	}
}

func (s *mirrorHealthStore) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.Marshal(s.data)
	if err != nil || len(data) > mirrorHealthMaxBytes {
		return
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".mirror-health-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(tmpName, s.path)
}
