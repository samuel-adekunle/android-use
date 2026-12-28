package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/samuel-adekunle/android-use/internal/config"
)

const DefaultCacheTTL = 30 * time.Second

// Cache stores the latest UI snapshot per canonical device ID, persisting across CLI calls and MCP restarts.
type Cache struct {
	mu         sync.Mutex
	runtimeDir string
	ttl        time.Duration
}

// NewCache creates a snapshot cache rooted at runtimeDir.
func NewCache(runtimeDir string, ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	return &Cache{
		runtimeDir: runtimeDir,
		ttl:        ttl,
	}
}

func (c *Cache) path(canonicalID string) string {
	return filepath.Join(c.runtimeDir, "ui-"+config.SanitizeID(canonicalID)+".json")
}

// Save assigns a monotonic snapshot ID and writes snap atomically for canonicalID.
func (c *Cache) Save(snap Snapshot) (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(c.runtimeDir, 0o700); err != nil {
		return snap, err
	}
	now := time.Now().UnixMilli()
	snap.CapturedAt = now
	snap.SnapshotID = strconv.FormatInt(now, 36)
	data, err := json.Marshal(snap)
	if err != nil {
		return snap, err
	}
	tmp, err := os.CreateTemp(c.runtimeDir, ".ui-*.tmp")
	if err != nil {
		return snap, err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return snap, err
	}
	_ = tmp.Chmod(0o600)
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return snap, err
	}
	if err := os.Rename(tmpPath, c.path(snap.CanonicalID)); err != nil {
		return snap, err
	}
	return snap, nil
}

// Load returns the cached snapshot if present and fresh.
func (c *Cache) Load(canonicalID string) (*Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, err := os.ReadFile(c.path(canonicalID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("no cached snapshot; call snapshot first")
		}
		return nil, err
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, err
	}
	age := time.Since(time.UnixMilli(snap.CapturedAt))
	if age > c.ttl {
		return nil, fmt.Errorf("snapshot %s is stale (%s old); take a fresh snapshot", snap.SnapshotID, age.Round(time.Second))
	}
	return &snap, nil
}

// ResolveElement looks up uid in canonicalID's cached snapshot, enforcing snapshot_id match when provided.
func (c *Cache) ResolveElement(canonicalID, uid, snapshotID string) (Element, error) {
	snap, err := c.Load(canonicalID)
	if err != nil {
		return Element{}, err
	}
	if snapshotID != "" && snap.SnapshotID != snapshotID {
		return Element{}, fmt.Errorf("snapshot_id mismatch (got %q, current %q); take a fresh snapshot", snapshotID, snap.SnapshotID)
	}
	for _, el := range snap.Elements {
		if el.UID == uid {
			return el, nil
		}
	}
	return Element{}, fmt.Errorf("element %q not found in snapshot %s", uid, snap.SnapshotID)
}

// Invalidate removes the cached snapshot for canonicalID after a mutating action.
func (c *Cache) Invalidate(canonicalID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = os.Remove(c.path(canonicalID))
}
