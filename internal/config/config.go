package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefaultTTLSeconds       = 180
	DefaultWaitMS           = 8000
	DefaultGraceSeconds     = 45
	DefaultWaiterTTLSeconds = 900
	DefaultTCPPort          = 5555
)

var validCanonicalIDRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// DeviceConfig defines an optional local alias for a physical Android device.
type DeviceConfig struct {
	USBSerial    string `json:"usb_serial,omitempty"`
	Host         string `json:"host,omitempty"`
	TCPPort      int    `json:"tcp_port,omitempty"`
	MDNSService  string `json:"mdns_service,omitempty"`
	AutoArmTCPIP bool   `json:"auto_arm_tcpip,omitempty"`
}

// LeaseConfig configures per-device mutual exclusion and FIFO queue timers.
type LeaseConfig struct {
	TTLSeconds       int `json:"ttl_seconds,omitempty"`
	WaitMS           int `json:"wait_ms,omitempty"`
	GraceSeconds     int `json:"grace_seconds,omitempty"`
	WaiterTTLSeconds int `json:"waiter_ttl_seconds,omitempty"`
}

// Config represents ~/.config/android-use/devices.json.
type Config struct {
	Default string                  `json:"default,omitempty"`
	Devices map[string]DeviceConfig `json:"devices,omitempty"`
	Lease   LeaseConfig             `json:"lease,omitempty"`
}

// DefaultConfig returns a valid Config populated with safe defaults.
func DefaultConfig() Config {
	return Config{
		Devices: map[string]DeviceConfig{},
		Lease: LeaseConfig{
			TTLSeconds:       DefaultTTLSeconds,
			WaitMS:           DefaultWaitMS,
			GraceSeconds:     DefaultGraceSeconds,
			WaiterTTLSeconds: DefaultWaiterTTLSeconds,
		},
	}
}

// ConfigPath returns the resolved devices.json path.
func ConfigPath() string {
	if p := strings.TrimSpace(os.Getenv("ANDROID_USE_CONFIG")); p != "" {
		return p
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "android-use", "devices.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", "devices.json")
	}
	return filepath.Join(home, ".config", "android-use", "devices.json")
}

// RuntimeDir returns the directory used for leases, UI snapshot caches, and dirty device restore state.
func RuntimeDir() string {
	if d := strings.TrimSpace(os.Getenv("ANDROID_USE_LEASE_DIR")); d != "" {
		return d
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return filepath.Join(xdg, "android-use")
	}
	uid := os.Getuid()
	if uid >= 0 {
		candidate := filepath.Join("/run/user", strconv.Itoa(uid))
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return filepath.Join(candidate, "android-use")
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "android-use")
	}
	return filepath.Join(os.TempDir(), "android-use")
}

// SanitizeID normalizes a device identifier for safe use in filenames.
func SanitizeID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "unknown"
	}
	s = validCanonicalIDRe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "._-")
	if s == "" {
		return "unknown"
	}
	return s
}

// Load reads devices.json (if present) and applies defaults and env overrides.
func Load() (Config, error) {
	return LoadFromPath(ConfigPath())
}

// LoadFromPath reads a config file from path; a missing file returns defaults with nil error.
func LoadFromPath(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return cfg, fmt.Errorf("read config %s: %w", path, err)
		}
	} else if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	if cfg.Devices == nil {
		cfg.Devices = map[string]DeviceConfig{}
	}
	for alias, dev := range cfg.Devices {
		if dev.TCPPort <= 0 {
			dev.TCPPort = DefaultTCPPort
			cfg.Devices[alias] = dev
		}
	}
	if cfg.Lease.TTLSeconds < 15 {
		cfg.Lease.TTLSeconds = DefaultTTLSeconds
	}
	if cfg.Lease.WaitMS < 0 || cfg.Lease.WaitMS > 12000 {
		cfg.Lease.WaitMS = DefaultWaitMS
	}
	if cfg.Lease.GraceSeconds < 5 || cfg.Lease.GraceSeconds > 300 {
		cfg.Lease.GraceSeconds = DefaultGraceSeconds
	}
	if cfg.Lease.WaiterTTLSeconds < 60 || cfg.Lease.WaiterTTLSeconds > 7200 {
		cfg.Lease.WaiterTTLSeconds = DefaultWaiterTTLSeconds
	}
	applyEnvOverrides(&cfg.Lease)
	return cfg, nil
}

func applyEnvOverrides(l *LeaseConfig) {
	if v, ok := parseEnvInt("ANDROID_USE_TTL_SECONDS"); ok && v >= 15 {
		l.TTLSeconds = v
	}
	if v, ok := parseEnvInt("ANDROID_USE_WAIT_MS"); ok && v >= 0 && v <= 12000 {
		l.WaitMS = v
	}
	if v, ok := parseEnvInt("ANDROID_USE_GRACE_SECONDS"); ok && v >= 5 && v <= 300 {
		l.GraceSeconds = v
	}
	if v, ok := parseEnvInt("ANDROID_USE_WAITER_TTL_SECONDS"); ok && v >= 60 && v <= 7200 {
		l.WaiterTTLSeconds = v
	}
}

func parseEnvInt(name string) (int, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return n, true
}
