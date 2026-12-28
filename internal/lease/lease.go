package lease

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/samuel-adekunle/android-use/internal/config"
)

// Caller identifies the agent/session/process attempting to acquire or release a device lease.
type Caller struct {
	Agent         string `json:"agent"`
	SessionID     string `json:"session_id"`
	RootSessionID string `json:"root_session_id"`
	PeerKey       string `json:"peer_key"`
	PID           int    `json:"pid,omitempty"`
	Note          string `json:"note,omitempty"`
}

// Normalize fills defaults for RootSessionID and PeerKey.
func (c Caller) Normalize() Caller {
	if c.Agent == "" {
		c.Agent = "cli"
	}
	if c.SessionID == "" {
		if c.PID > 0 {
			c.SessionID = fmt.Sprintf("%d", c.PID)
		} else {
			c.SessionID = fmt.Sprintf("%d", os.Getpid())
		}
	}
	if c.RootSessionID == "" {
		c.RootSessionID = c.SessionID
	}
	if c.PeerKey == "" {
		c.PeerKey = c.Agent + ":" + c.RootSessionID
	}
	if c.Agent == "cli" && c.PID <= 0 {
		c.PID = os.Getpid()
	}
	return c
}

// ActiveLease describes the current device lock holder.
type ActiveLease struct {
	PeerKey       string `json:"peer_key"`
	Agent         string `json:"agent"`
	SessionID     string `json:"session_id"`
	RootSessionID string `json:"root_session_id"`
	PID           int    `json:"pid,omitempty"`
	AcquiredAt    int64  `json:"acquired_at"`
	RenewedAt     int64  `json:"renewed_at"`
	ExpiresAt     int64  `json:"expires_at"`
	LastTool      string `json:"last_tool,omitempty"`
	Note          string `json:"note,omitempty"`
}

// Reservation holds a temporary grace window after release or handoff so the target peer cannot be barged in on.
type Reservation struct {
	PeerKey    string `json:"peer_key"`
	ReservedBy string `json:"reserved_by"`
	ReservedAt int64  `json:"reserved_at"`
	ExpiresAt  int64  `json:"expires_at"`
}

// WaiterEntry records a queued peer waiting for the device.
type WaiterEntry struct {
	PeerKey    string `json:"peer_key"`
	SessionID  string `json:"session_id"`
	EnqueuedAt int64  `json:"enqueued_at"`
	UpdatedAt  int64  `json:"updated_at"`
	ExpiresAt  int64  `json:"expires_at"`
	Note       string `json:"note,omitempty"`
}

// State is persisted per canonical device ID.
type State struct {
	Version     int           `json:"version"`
	CanonicalID string        `json:"canonical_id"`
	Active      *ActiveLease  `json:"active"`
	Reservation *Reservation  `json:"reservation"`
	Waiters     []WaiterEntry `json:"waiters"`
}

// Decision is returned by AcquireOrRenew.
type Decision struct {
	Allowed       bool         `json:"allowed"`
	CanonicalID   string       `json:"canonical_id"`
	Reason        string       `json:"reason,omitempty"`
	HolderPeerKey string       `json:"holder_peer_key,omitempty"`
	QueuePosition int          `json:"queue_position,omitempty"`
	RemainingSec  int64        `json:"remaining_seconds,omitempty"`
	Active        *ActiveLease `json:"active,omitempty"`
	Reservation   *Reservation `json:"reservation,omitempty"`
}

// ReleaseResult summarizes a release or yield operation.
type ReleaseResult struct {
	OK                  bool          `json:"ok"`
	CanonicalID         string        `json:"canonical_id"`
	Released            bool          `json:"released"`
	RemovedWaiter       bool          `json:"removed_waiter,omitempty"`
	ClearedReservation  bool          `json:"cleared_reservation,omitempty"`
	PromotedReservation *Reservation  `json:"promoted_reservation,omitempty"`
	NextWaiter          *WaiterEntry  `json:"next_waiter,omitempty"`
	Waiters             []WaiterEntry `json:"waiters"`
}

// Manager coordinates per-device locks using flock and atomic JSON files.
type Manager struct {
	Dir string
	Cfg config.LeaseConfig
	Now func() time.Time
}

// NewManager creates a Manager using dir and cfg.
func NewManager(dir string, cfg config.LeaseConfig) *Manager {
	if cfg.TTLSeconds < 15 {
		cfg.TTLSeconds = config.DefaultTTLSeconds
	}
	if cfg.WaitMS < 0 || cfg.WaitMS > 12000 {
		cfg.WaitMS = config.DefaultWaitMS
	}
	if cfg.GraceSeconds < 5 || cfg.GraceSeconds > 300 {
		cfg.GraceSeconds = config.DefaultGraceSeconds
	}
	if cfg.WaiterTTLSeconds < 60 || cfg.WaiterTTLSeconds > 7200 {
		cfg.WaiterTTLSeconds = config.DefaultWaiterTTLSeconds
	}
	return &Manager{
		Dir: dir,
		Cfg: cfg,
		Now: time.Now,
	}
}

func (m *Manager) nowSec() int64 {
	if m.Now != nil {
		return m.Now().Unix()
	}
	return time.Now().Unix()
}

func (m *Manager) statePath(canonicalID string) string {
	return filepath.Join(m.Dir, "lease-"+config.SanitizeID(canonicalID)+".json")
}

func (m *Manager) lockPath(canonicalID string) string {
	return filepath.Join(m.Dir, "lease-"+config.SanitizeID(canonicalID)+".lock")
}

func (m *Manager) withLock(canonicalID string, fn func(st *State, now int64) (dirty bool, err error)) (*State, error) {
	id := config.SanitizeID(canonicalID)
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return nil, err
	}
	lf, err := os.OpenFile(m.lockPath(id), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	defer func() {
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	}()

	now := m.nowSec()
	st, err := m.loadStateLocked(id)
	if err != nil {
		return nil, err
	}
	pruned := m.pruneLocked(st, now)
	dirty, fnErr := fn(st, now)
	if (pruned || dirty) && fnErr == nil {
		if err := m.saveStateLocked(st); err != nil {
			return nil, err
		}
	}
	return st, fnErr
}

func (m *Manager) loadStateLocked(canonicalID string) (*State, error) {
	p := m.statePath(canonicalID)
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &State{Version: 1, CanonicalID: canonicalID, Waiters: []WaiterEntry{}}, nil
		}
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		// Recover cleanly from corrupt JSON rather than permanently wedging device access.
		return &State{Version: 1, CanonicalID: canonicalID, Waiters: []WaiterEntry{}}, nil
	}
	if st.CanonicalID == "" {
		st.CanonicalID = canonicalID
	}
	if st.Waiters == nil {
		st.Waiters = []WaiterEntry{}
	}
	return &st, nil
}

func (m *Manager) saveStateLocked(st *State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(m.Dir, ".lease-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	_ = tmp.Chmod(0o600)
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, m.statePath(st.CanonicalID))
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func (m *Manager) pruneLocked(st *State, now int64) bool {
	dirty := false
	if st.Active != nil {
		expired := st.Active.ExpiresAt <= now
		deadCLI := st.Active.Agent == "cli" && st.Active.PID > 0 && !isPIDAlive(st.Active.PID)
		if expired || deadCLI {
			st.Active = nil
			dirty = true
		}
	}
	if st.Reservation != nil && st.Reservation.ExpiresAt <= now {
		st.Reservation = nil
		dirty = true
	}
	if len(st.Waiters) > 0 {
		kept := st.Waiters[:0]
		for _, w := range st.Waiters {
			if w.ExpiresAt > now {
				kept = append(kept, w)
			} else {
				dirty = true
			}
		}
		st.Waiters = kept
	}
	if st.Active == nil && st.Reservation == nil && len(st.Waiters) > 0 {
		m.promoteWaiterLocked(st, now, "expired-holder")
		dirty = true
	}
	return dirty
}

func (m *Manager) promoteWaiterLocked(st *State, now int64, by string) *Reservation {
	if len(st.Waiters) == 0 {
		return nil
	}
	next := st.Waiters[0]
	st.Waiters = st.Waiters[1:]
	res := &Reservation{
		PeerKey:    next.PeerKey,
		ReservedBy: by,
		ReservedAt: now,
		ExpiresAt:  now + int64(m.Cfg.GraceSeconds),
	}
	st.Reservation = res
	return res
}

func waiterIndex(waiters []WaiterEntry, peerKey string) int {
	for i, w := range waiters {
		if w.PeerKey == peerKey {
			return i
		}
	}
	return -1
}

func removeWaiter(waiters []WaiterEntry, peerKey string) ([]WaiterEntry, bool) {
	idx := waiterIndex(waiters, peerKey)
	if idx < 0 {
		return waiters, false
	}
	return append(waiters[:idx], waiters[idx+1:]...), true
}

func (m *Manager) tryAcquireOnce(canonicalID string, caller Caller, toolName string) (Decision, error) {
	caller = caller.Normalize()
	var dec Decision
	_, err := m.withLock(canonicalID, func(st *State, now int64) (bool, error) {
		dec = Decision{CanonicalID: st.CanonicalID}
		if st.Active != nil {
			if st.Active.PeerKey == caller.PeerKey {
				st.Active.SessionID = caller.SessionID
				st.Active.RenewedAt = now
				st.Active.ExpiresAt = now + int64(m.Cfg.TTLSeconds)
				if toolName != "" {
					st.Active.LastTool = toolName
				}
				dec.Allowed = true
				dec.Active = st.Active
				return true, nil
			}
			// Another peer holds the active lease.
			idx := waiterIndex(st.Waiters, caller.PeerKey)
			if idx < 0 {
				st.Waiters = append(st.Waiters, WaiterEntry{
					PeerKey:    caller.PeerKey,
					SessionID:  caller.SessionID,
					EnqueuedAt: now,
					UpdatedAt:  now,
					ExpiresAt:  now + int64(m.Cfg.WaiterTTLSeconds),
					Note:       caller.Note,
				})
				idx = len(st.Waiters) - 1
			} else {
				st.Waiters[idx].UpdatedAt = now
				st.Waiters[idx].ExpiresAt = now + int64(m.Cfg.WaiterTTLSeconds)
				if caller.Note != "" {
					st.Waiters[idx].Note = caller.Note
				}
			}
			rem := st.Active.ExpiresAt - now
			if rem < 0 {
				rem = 0
			}
			dec.Allowed = false
			dec.HolderPeerKey = st.Active.PeerKey
			dec.QueuePosition = idx + 1
			dec.RemainingSec = rem
			dec.Active = st.Active
			dec.Reservation = st.Reservation
			dec.Reason = fmt.Sprintf(
				"Android device %q is leased by %s (%ds remaining). You are queued at #%d. Coordinate handoff with %s via send_message / opencode-agy-bridge (or wait) instead of polling.",
				st.CanonicalID, st.Active.PeerKey, rem, idx+1, st.Active.PeerKey,
			)
			return true, nil
		}
		if st.Reservation != nil && st.Reservation.PeerKey != caller.PeerKey {
			idx := waiterIndex(st.Waiters, caller.PeerKey)
			if idx < 0 {
				st.Waiters = append(st.Waiters, WaiterEntry{
					PeerKey:    caller.PeerKey,
					SessionID:  caller.SessionID,
					EnqueuedAt: now,
					UpdatedAt:  now,
					ExpiresAt:  now + int64(m.Cfg.WaiterTTLSeconds),
					Note:       caller.Note,
				})
				idx = len(st.Waiters) - 1
			}
			rem := st.Reservation.ExpiresAt - now
			if rem < 0 {
				rem = 0
			}
			dec.Allowed = false
			dec.HolderPeerKey = st.Reservation.PeerKey
			dec.QueuePosition = idx + 1
			dec.RemainingSec = rem
			dec.Reservation = st.Reservation
			dec.Reason = fmt.Sprintf(
				"Android device %q is reserved for %s (%ds grace remaining). You are queued at #%d.",
				st.CanonicalID, st.Reservation.PeerKey, rem, idx+1,
			)
			return true, nil
		}
		st.Waiters, _ = removeWaiter(st.Waiters, caller.PeerKey)
		st.Reservation = nil
		st.Active = &ActiveLease{
			PeerKey:       caller.PeerKey,
			Agent:         caller.Agent,
			SessionID:     caller.SessionID,
			RootSessionID: caller.RootSessionID,
			PID:           caller.PID,
			AcquiredAt:    now,
			RenewedAt:     now,
			ExpiresAt:     now + int64(m.Cfg.TTLSeconds),
			LastTool:      toolName,
			Note:          caller.Note,
		}
		dec.Allowed = true
		dec.Active = st.Active
		return true, nil
	})
	return dec, err
}

// AcquireOrRenew acquires the lease for caller, waiting up to waitMS while releasing flock between polls.
func (m *Manager) AcquireOrRenew(canonicalID string, caller Caller, toolName string, waitMS int) (Decision, error) {
	if waitMS < 0 {
		waitMS = m.Cfg.WaitMS
	}
	deadline := time.Now().Add(time.Duration(waitMS) * time.Millisecond)
	for {
		dec, err := m.tryAcquireOnce(canonicalID, caller, toolName)
		if err != nil || dec.Allowed || waitMS == 0 || time.Now().After(deadline) {
			return dec, err
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// Renew extends an active lease if held by caller's PeerKey.
func (m *Manager) Renew(canonicalID string, caller Caller, toolName string) error {
	caller = caller.Normalize()
	_, err := m.withLock(canonicalID, func(st *State, now int64) (bool, error) {
		if st.Active == nil || st.Active.PeerKey != caller.PeerKey {
			return false, nil
		}
		st.Active.RenewedAt = now
		st.Active.ExpiresAt = now + int64(m.Cfg.TTLSeconds)
		if toolName != "" {
			st.Active.LastTool = toolName
		}
		return true, nil
	})
	return err
}

// Release releases the active lease if held by caller (or if force is true) and promotes waiters[0].
func (m *Manager) Release(canonicalID string, caller Caller, force bool) (ReleaseResult, error) {
	caller = caller.Normalize()
	var res ReleaseResult
	_, err := m.withLock(canonicalID, func(st *State, now int64) (bool, error) {
		res = ReleaseResult{OK: true, CanonicalID: st.CanonicalID, Waiters: st.Waiters}
		dirty := false
		if st.Active != nil && (force || st.Active.PeerKey == caller.PeerKey || st.Active.SessionID == caller.SessionID) {
			st.Active = nil
			res.Released = true
			dirty = true
			if len(st.Waiters) > 0 {
				promoted := m.promoteWaiterLocked(st, now, caller.PeerKey)
				res.PromotedReservation = promoted
				nextCopy := WaiterEntry{
					PeerKey:    promoted.PeerKey,
					EnqueuedAt: now,
					UpdatedAt:  now,
					ExpiresAt:  promoted.ExpiresAt,
				}
				res.NextWaiter = &nextCopy
			}
		}
		res.Waiters = st.Waiters
		return dirty, nil
	})
	return res, err
}

// Handoff releases the active lease (if held by fromCaller or force) and reserves canonicalID for targetPeer.
func (m *Manager) Handoff(canonicalID string, fromCaller Caller, targetPeer string, graceSec int, force bool) (*Reservation, error) {
	fromCaller = fromCaller.Normalize()
	target := strings.TrimSpace(targetPeer)
	if target == "" {
		return nil, errors.New("target peer (<agent:id>) is required")
	}
	if !strings.Contains(target, ":") {
		target = "agy:" + target
	}
	if graceSec <= 0 {
		graceSec = m.Cfg.GraceSeconds
	}
	if graceSec < 5 || graceSec > 300 {
		return nil, fmt.Errorf("grace must be 5..300 seconds, got %d", graceSec)
	}
	var out *Reservation
	_, err := m.withLock(canonicalID, func(st *State, now int64) (bool, error) {
		if st.Active != nil && !force && st.Active.PeerKey != fromCaller.PeerKey && st.Active.SessionID != fromCaller.SessionID {
			return false, fmt.Errorf("device %q is held by %s (pass --force to override)", st.CanonicalID, st.Active.PeerKey)
		}
		st.Active = nil
		st.Waiters, _ = removeWaiter(st.Waiters, target)
		out = &Reservation{
			PeerKey:    target,
			ReservedBy: fromCaller.PeerKey,
			ReservedAt: now,
			ExpiresAt:  now + int64(graceSec),
		}
		st.Reservation = out
		return true, nil
	})
	return out, err
}

// Enqueue adds or refreshes caller in the FIFO waiter queue and returns its 1-based queue position.
func (m *Manager) Enqueue(canonicalID string, caller Caller) (int, *State, error) {
	caller = caller.Normalize()
	pos := 0
	st, err := m.withLock(canonicalID, func(st *State, now int64) (bool, error) {
		idx := waiterIndex(st.Waiters, caller.PeerKey)
		if idx < 0 {
			st.Waiters = append(st.Waiters, WaiterEntry{
				PeerKey:    caller.PeerKey,
				SessionID:  caller.SessionID,
				EnqueuedAt: now,
				UpdatedAt:  now,
				ExpiresAt:  now + int64(m.Cfg.WaiterTTLSeconds),
				Note:       caller.Note,
			})
			idx = len(st.Waiters) - 1
		} else {
			st.Waiters[idx].UpdatedAt = now
			st.Waiters[idx].ExpiresAt = now + int64(m.Cfg.WaiterTTLSeconds)
			if caller.Note != "" {
				st.Waiters[idx].Note = caller.Note
			}
		}
		pos = idx + 1
		return true, nil
	})
	return pos, st, err
}

// Yield removes caller from the waiter queue and clears any reservation held for caller.
func (m *Manager) Yield(canonicalID string, caller Caller) (ReleaseResult, error) {
	caller = caller.Normalize()
	var res ReleaseResult
	_, err := m.withLock(canonicalID, func(st *State, now int64) (bool, error) {
		res = ReleaseResult{OK: true, CanonicalID: st.CanonicalID}
		dirty := false
		var removed bool
		st.Waiters, removed = removeWaiter(st.Waiters, caller.PeerKey)
		if removed {
			res.RemovedWaiter = true
			dirty = true
		}
		if st.Reservation != nil && st.Reservation.PeerKey == caller.PeerKey {
			st.Reservation = nil
			res.ClearedReservation = true
			dirty = true
			if st.Active == nil && len(st.Waiters) > 0 {
				promoted := m.promoteWaiterLocked(st, now, caller.PeerKey)
				res.PromotedReservation = promoted
			}
		}
		res.Waiters = st.Waiters
		return dirty, nil
	})
	return res, err
}

// Status returns the pruned lease state for canonicalID.
func (m *Manager) Status(canonicalID string) (*State, error) {
	return m.withLock(canonicalID, func(_ *State, _ int64) (bool, error) {
		return false, nil
	})
}

// ListStates returns pruned lease states across all known lease-*.json files in m.Dir.
func (m *Manager) ListStates() ([]*State, error) {
	entries, err := os.ReadDir(m.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []*State{}, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "lease-") && strings.HasSuffix(name, ".json") {
			id := strings.TrimSuffix(strings.TrimPrefix(name, "lease-"), ".json")
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	out := make([]*State, 0, len(ids))
	for _, id := range ids {
		st, err := m.Status(id)
		if err != nil {
			continue
		}
		out = append(out, st)
	}
	return out, nil
}

// ReleaseBySession releases every active lease held by sessionID or peerKey across all devices.
func (m *Manager) ReleaseBySession(sessionID, peerKey string) ([]string, error) {
	entries, err := os.ReadDir(m.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var released []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "lease-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "lease-"), ".json")
		res, err := m.Release(id, Caller{SessionID: sessionID, PeerKey: peerKey}, false)
		if err == nil && res.Released {
			released = append(released, id)
		}
	}
	return released, nil
}
