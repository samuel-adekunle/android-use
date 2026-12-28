package adb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/samuel-adekunle/android-use/internal/config"
)

// DeviceDirtyState tracks temporary device mutations that must be restored even after crashes.
type DeviceDirtyState struct {
	CanonicalID string `json:"canonical_id"`
	PriorIME    string `json:"prior_ime,omitempty"`
	PriorStayOn string `json:"prior_stayon,omitempty"`
	UpdatedAt   string `json:"updated_at"`
}

func dirtyStatePath(runtimeDir, canonicalID string) string {
	return filepath.Join(runtimeDir, "device-"+config.SanitizeID(canonicalID)+".json")
}

// LoadDirtyState reads any pending restore record for canonicalID.
func LoadDirtyState(runtimeDir, canonicalID string) (*DeviceDirtyState, error) {
	p := dirtyStatePath(runtimeDir, canonicalID)
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var st DeviceDirtyState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse dirty state %s: %w", p, err)
	}
	return &st, nil
}

// SaveDirtyState atomically persists temporary device overrides before mutating the device.
func SaveDirtyState(runtimeDir string, st DeviceDirtyState) error {
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return err
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	p := dirtyStatePath(runtimeDir, st.CanonicalID)
	tmp, err := os.CreateTemp(runtimeDir, ".device-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, p)
}

// ClearDirtyState removes the pending restore record once restoration succeeds.
func ClearDirtyState(runtimeDir, canonicalID string) error {
	err := os.Remove(dirtyStatePath(runtimeDir, canonicalID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// EnsureRestored restores any persisted prior IME or stayon override and clears the dirty file on success.
func EnsureRestored(ctx context.Context, runner Runner, runtimeDir, transport, canonicalID string) error {
	st, err := LoadDirtyState(runtimeDir, canonicalID)
	if err != nil || st == nil {
		return err
	}
	var errs []error
	if st.PriorIME != "" {
		if err := ValidateIMEID(st.PriorIME); err != nil {
			errs = append(errs, err)
		} else {
			if _, _, err := ShellExec(ctx, runner, transport, "ime", "set", st.PriorIME); err != nil {
				if _, _, err2 := ShellExec(ctx, runner, transport, "settings", "put", "secure", "default_input_method", st.PriorIME); err2 != nil {
					errs = append(errs, fmt.Errorf("restore IME %s: %w / %w", st.PriorIME, err, err2))
				}
			} else {
				st.PriorIME = ""
			}
		}
	}
	if st.PriorStayOn != "" {
		val := strings.TrimSpace(st.PriorStayOn)
		switch val {
		case "true", "false", "usb", "ac", "wireless":
			if _, _, err := ShellExec(ctx, runner, transport, "svc", "power", "stayon", val); err != nil {
				errs = append(errs, fmt.Errorf("restore stayon %s: %w", val, err))
			} else {
				st.PriorStayOn = ""
			}
		default:
			st.PriorStayOn = ""
		}
	}
	if len(errs) > 0 {
		_ = SaveDirtyState(runtimeDir, *st)
		return errors.Join(errs...)
	}
	return ClearDirtyState(runtimeDir, canonicalID)
}
