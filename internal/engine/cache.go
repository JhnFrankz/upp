package engine

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"time"

	"github.com/JhnFrankz/upp/internal/adapters"
)

// DefaultCheckCacheTTL is the short validity window for persisted check results
// so consecutive `upp list`, `upp update -n`, and `upp update` invocations avoid
// re-probing package managers and remote registries.
const DefaultCheckCacheTTL = 60 * time.Second

const checkCacheVersion = 1

type cachedOutcome struct {
	ToolID          string      `json:"tool_id"`
	ToolName        string      `json:"tool_name"`
	Status          CheckStatus `json:"status"`
	CurrentVersion  string      `json:"current_version,omitempty"`
	LatestVersion   string      `json:"latest_version,omitempty"`
	UpdateAvailable bool        `json:"update_available,omitempty"`
	CheckedAt       time.Time   `json:"checked_at"`
}

type checkCacheFile struct {
	Version  int                      `json:"version"`
	OS       string                   `json:"os"`
	PathHash string                   `json:"path_hash"`
	Entries  map[string]cachedOutcome `json:"entries"`
}

type checkCache struct {
	path  string
	ttl   time.Duration
	nowFn func() time.Time
}

func newCheckCache(path string, ttl time.Duration) *checkCache {
	if path == "" || ttl <= 0 {
		return nil
	}
	return &checkCache{
		path:  path,
		ttl:   ttl,
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

func (c *checkCache) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now().UTC()
}

func pathHash() string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(os.Getenv("PATH")))
	return fmt.Sprintf("%016x", h.Sum64())
}

// Load returns fresh cached outcomes matching osName and the current PATH.
// Missing, corrupt, or mismatched cache files return an empty map.
func (c *checkCache) Load(osName string) map[string]cachedOutcome {
	if c == nil || c.path == "" {
		return nil
	}
	data, err := os.ReadFile(c.path)
	if err != nil {
		return nil
	}
	var f checkCacheFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil
	}
	if f.Version != checkCacheVersion || f.OS != osName || f.PathHash != pathHash() {
		return nil
	}
	now := c.now()
	fresh := make(map[string]cachedOutcome, len(f.Entries))
	for k, e := range f.Entries {
		if e.CheckedAt.IsZero() || e.CheckedAt.After(now.Add(time.Second)) {
			continue
		}
		if now.Sub(e.CheckedAt) <= c.ttl {
			fresh[k] = e
		}
	}
	return fresh
}

// Save atomically persists entries to disk (best-effort).
func (c *checkCache) Save(osName string, entries map[string]cachedOutcome) {
	if c == nil || c.path == "" || len(entries) == 0 {
		return
	}
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "check-cache-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()

	payload := checkCacheFile{
		Version:  checkCacheVersion,
		OS:       osName,
		PathHash: pathHash(),
		Entries:  entries,
	}
	if err := json.NewEncoder(tmp).Encode(payload); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Chmod(tmpName, 0o600)
	if err := os.Rename(tmpName, c.path); err != nil {
		return
	}
	renamed = true
}

// Invalidate deletes the cache file if it exists.
func (c *checkCache) Invalidate() {
	if c == nil || c.path == "" {
		return
	}
	_ = os.Remove(c.path)
}

func (e cachedOutcome) toCheckOutcome() CheckOutcome {
	return CheckOutcome{
		ToolID:          e.ToolID,
		ToolName:        e.ToolName,
		Status:          e.Status,
		CurrentVersion:  e.CurrentVersion,
		LatestVersion:   e.LatestVersion,
		UpdateAvailable: e.UpdateAvailable,
		RawUpdateInfo: adapters.UpdateInfo{
			CurrentVersion:  e.CurrentVersion,
			LatestVersion:   e.LatestVersion,
			UpdateAvailable: e.UpdateAvailable,
		},
	}
}

func adapterCheckID(a adapters.Adapter) string {
	if a == nil {
		return ""
	}
	if id := a.Info().ID; id != "" {
		return id
	}
	return a.Name()
}
