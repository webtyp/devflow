package devflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	gitmod "webtyp.com/git"
)

type gateFailureEntry struct {
	State   string `json:"state"`
	Reason  string `json:"reason"`
	LogPath string `json:"log_path"`
}

var gateFailureCacheMu sync.Mutex

func gateFailureCachePath() string {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		dir, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		base = dir
	}
	return filepath.Join(base, "devflow", "gate_failures.json")
}

func readGateFailureCacheLocked(path string) map[string]gateFailureEntry {
	out := make(map[string]gateFailureEntry)
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(data, &out)
	return out
}

func writeGateFailureCacheLocked(path string, m map[string]gateFailureEntry) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o644)
}

func loadGateFailure(dir string) (reason, logPath string, ok bool) {
	path := gateFailureCachePath()
	if path == "" {
		return "", "", false
	}
	state, err := gitmod.NewTestCache(dir).GetGitState()
	if err != nil || state == "" {
		return "", "", false
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = filepath.Clean(dir)
	}

	gateFailureCacheMu.Lock()
	defer gateFailureCacheMu.Unlock()
	m := readGateFailureCacheLocked(path)
	entry, exists := m[absDir]
	if !exists || entry.State != state || entry.Reason == "" {
		return "", "", false
	}
	return entry.Reason, entry.LogPath, true
}

func recordGateFailure(dir, reason, logPath string) {
	path := gateFailureCachePath()
	if path == "" || reason == "" {
		return
	}
	state, err := gitmod.NewTestCache(dir).GetGitState()
	if err != nil || state == "" {
		return
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = filepath.Clean(dir)
	}

	gateFailureCacheMu.Lock()
	defer gateFailureCacheMu.Unlock()
	m := readGateFailureCacheLocked(path)
	m[absDir] = gateFailureEntry{
		State:   state,
		Reason:  reason,
		LogPath: logPath,
	}
	writeGateFailureCacheLocked(path, m)
}

func clearGateFailure(dir string) {
	path := gateFailureCachePath()
	if path == "" {
		return
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = filepath.Clean(dir)
	}

	gateFailureCacheMu.Lock()
	defer gateFailureCacheMu.Unlock()
	m := readGateFailureCacheLocked(path)
	if _, exists := m[absDir]; !exists {
		return
	}
	delete(m, absDir)
	writeGateFailureCacheLocked(path, m)
}
