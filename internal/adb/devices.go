package adb

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/samuel-adekunle/android-use/internal/config"
)

const (
	TransportUSB      = "usb"
	TransportMDNSTLS  = "mdns_tls"
	TransportTCP      = "tcp"
	mdnsTLSSuffix     = "._adb-tls-connect._tcp"
	adbMDNSPrefix     = "adb-"
	defaultADBTimeout = 10
)

var (
	serialCacheMu sync.Mutex
	serialCache   = map[string]string{} // transport_id -> canonical hardware serial
	mdnsSerialRe  = regexp.MustCompile(`^adb-([A-Za-z0-9._-]+?)-[A-Za-z0-9]+$`)
)

// TransportEntry represents one raw row from `adb devices -l`.
type TransportEntry struct {
	Transport   string `json:"transport"`
	Kind        string `json:"kind"`
	State       string `json:"state"`
	TransportID string `json:"transport_id,omitempty"`
	Model       string `json:"model,omitempty"`
	Device      string `json:"device,omitempty"`
	USB         string `json:"usb,omitempty"`
	CanonicalID string `json:"canonical_id"`
}

// MDNSService represents one row from `adb mdns services`.
type MDNSService struct {
	Name     string `json:"name"`
	Service  string `json:"service"`
	Endpoint string `json:"endpoint"`
}

// DeviceInfo represents a deduplicated physical Android device across all active transports.
type DeviceInfo struct {
	CanonicalID        string           `json:"canonical_id"`
	Alias              string           `json:"alias,omitempty"`
	PreferredTransport string           `json:"preferred_transport"`
	PreferredKind      string           `json:"preferred_kind"`
	State              string           `json:"state"`
	Model              string           `json:"model,omitempty"`
	Device             string           `json:"device,omitempty"`
	Transports         []TransportEntry `json:"transports"`
}

// ClassifyTransport returns TransportUSB, TransportMDNSTLS, or TransportTCP.
func ClassifyTransport(transport string) string {
	if strings.Contains(transport, mdnsTLSSuffix) {
		return TransportMDNSTLS
	}
	if strings.Contains(transport, ":") {
		return TransportTCP
	}
	return TransportUSB
}

func transportRank(kind string) int {
	switch kind {
	case TransportUSB:
		return 1
	case TransportMDNSTLS:
		return 2
	case TransportTCP:
		return 3
	default:
		return 4
	}
}

// ExtractMDNSSerial attempts to extract the hardware serial prefix from an adb mDNS TLS transport name.
func ExtractMDNSSerial(transport string) string {
	base := transport
	if idx := strings.Index(base, "._adb-"); idx > 0 {
		base = base[:idx]
	}
	if m := mdnsSerialRe.FindStringSubmatch(base); len(m) == 2 {
		return m[1]
	}
	return ""
}

// ParseDevicesOutput parses the stdout of `adb devices -l`.
func ParseDevicesOutput(out string) []TransportEntry {
	var entries []TransportEntry
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		e := TransportEntry{
			Transport: fields[0],
			Kind:      ClassifyTransport(fields[0]),
			State:     fields[1],
		}
		for _, tok := range fields[2:] {
			k, v, ok := strings.Cut(tok, ":")
			if !ok {
				continue
			}
			switch k {
			case "transport_id":
				e.TransportID = v
			case "model":
				e.Model = v
			case "device":
				e.Device = v
			case "usb":
				e.USB = v
			}
		}
		entries = append(entries, e)
	}
	return entries
}

// ParseMDNSServices parses the stdout of `adb mdns services`.
func ParseMDNSServices(out string) []MDNSService {
	var services []MDNSService
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of discovered") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		services = append(services, MDNSService{
			Name:     fields[0],
			Service:  fields[1],
			Endpoint: fields[2],
		})
	}
	return services
}

// ListTransports queries `adb devices -l` and resolves canonical hardware serials.
func ListTransports(ctx context.Context, runner Runner, cfg config.Config) ([]TransportEntry, error) {
	stdout, _, err := runner.Run(ctx, "devices", "-l")
	if err != nil {
		return nil, err
	}
	entries := ParseDevicesOutput(string(stdout))
	for i := range entries {
		entries[i].CanonicalID = resolveCanonicalID(ctx, runner, cfg, entries[i])
	}
	return entries, nil
}

// ResetSerialCache clears cached transport_id -> ro.serialno entries (used in tests).
func ResetSerialCache() {
	serialCacheMu.Lock()
	defer serialCacheMu.Unlock()
	serialCache = map[string]string{}
}

func resolveCanonicalID(ctx context.Context, runner Runner, cfg config.Config, e TransportEntry) string {
	if e.Kind == TransportUSB && e.Transport != "" {
		return config.SanitizeID(e.Transport)
	}
	if e.Kind == TransportMDNSTLS {
		if s := ExtractMDNSSerial(e.Transport); s != "" {
			return config.SanitizeID(s)
		}
	}
	// Match configured host (IP or hostname) before shelling out.
	if e.Kind == TransportTCP {
		host, _, _ := splitHostPortLoose(e.Transport)
		if host != "" {
			for _, dev := range cfg.Devices {
				if dev.Host != "" && strings.EqualFold(dev.Host, host) && dev.USBSerial != "" {
					return config.SanitizeID(dev.USBSerial)
				}
			}
		}
	}
	if e.TransportID != "" {
		serialCacheMu.Lock()
		cached := serialCache[e.TransportID]
		serialCacheMu.Unlock()
		if cached != "" {
			return cached
		}
	}
	if e.State == "device" {
		if out, _, err := ShellExec(ctx, runner, e.Transport, "getprop", "ro.serialno"); err == nil {
			s := strings.TrimSpace(out)
			if s != "" {
				sanitized := config.SanitizeID(s)
				if e.TransportID != "" {
					serialCacheMu.Lock()
					serialCache[e.TransportID] = sanitized
					serialCacheMu.Unlock()
				}
				return sanitized
			}
		}
	}
	// Fall back to alias if host matches even without usb_serial populated.
	if e.Kind == TransportTCP {
		host, _, _ := splitHostPortLoose(e.Transport)
		for alias, dev := range cfg.Devices {
			if dev.Host != "" && strings.EqualFold(dev.Host, host) {
				return config.SanitizeID(alias)
			}
		}
	}
	return config.SanitizeID(e.Transport)
}

func aliasForCanonical(cfg config.Config, canonicalID string) string {
	for alias, dev := range cfg.Devices {
		if dev.USBSerial != "" && config.SanitizeID(dev.USBSerial) == canonicalID {
			return alias
		}
		if config.SanitizeID(alias) == canonicalID {
			return alias
		}
	}
	return ""
}

// ListDevices returns deduplicated physical devices sorted cleanly with preferred transport selected.
func ListDevices(ctx context.Context, runner Runner, cfg config.Config) ([]DeviceInfo, error) {
	transports, err := ListTransports(ctx, runner, cfg)
	if err != nil {
		return nil, err
	}
	grouped := map[string]*DeviceInfo{}
	for _, t := range transports {
		info, ok := grouped[t.CanonicalID]
		if !ok {
			info = &DeviceInfo{
				CanonicalID:        t.CanonicalID,
				Alias:              aliasForCanonical(cfg, t.CanonicalID),
				PreferredTransport: t.Transport,
				PreferredKind:      t.Kind,
				State:              t.State,
				Model:              t.Model,
				Device:             t.Device,
			}
			grouped[t.CanonicalID] = info
		} else {
			curReady := info.State == "device"
			newReady := t.State == "device"
			if (newReady && !curReady) || (newReady == curReady && transportRank(t.Kind) < transportRank(info.PreferredKind)) {
				info.PreferredTransport = t.Transport
				info.PreferredKind = t.Kind
				info.State = t.State
			}
			if info.Model == "" {
				info.Model = t.Model
			}
			if info.Device == "" {
				info.Device = t.Device
			}
		}
		info.Transports = append(info.Transports, t)
	}
	out := make([]DeviceInfo, 0, len(grouped))
	for _, d := range grouped {
		sort.Slice(d.Transports, func(i, j int) bool {
			return transportRank(d.Transports[i].Kind) < transportRank(d.Transports[j].Kind)
		})
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CanonicalID < out[j].CanonicalID
	})
	return out, nil
}

// CanonicalHint resolves a device selector (alias, serial, or transport) to a canonical ID without requiring adb.
func CanonicalHint(cfg config.Config, selector string) string {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		sel = cfg.Default
	}
	if sel == "" {
		for alias := range cfg.Devices {
			if sel == "" || alias < sel {
				sel = alias
			}
		}
	}
	if sel == "" {
		return "default"
	}
	if dev, ok := cfg.Devices[sel]; ok {
		if dev.USBSerial != "" {
			return config.SanitizeID(dev.USBSerial)
		}
		return config.SanitizeID(sel)
	}
	if host, _, hasPort := splitHostPortLoose(sel); hasPort {
		if dev, ok := cfg.Devices[host]; ok {
			if dev.USBSerial != "" {
				return config.SanitizeID(dev.USBSerial)
			}
			return config.SanitizeID(host)
		}
		for alias, dev := range cfg.Devices {
			if dev.Host != "" && strings.EqualFold(dev.Host, host) {
				if dev.USBSerial != "" {
					return config.SanitizeID(dev.USBSerial)
				}
				return config.SanitizeID(alias)
			}
		}
	}
	if s := ExtractMDNSSerial(sel); s != "" {
		return config.SanitizeID(s)
	}
	for alias, dev := range cfg.Devices {
		if dev.USBSerial != "" && config.SanitizeID(dev.USBSerial) == config.SanitizeID(sel) {
			return config.SanitizeID(dev.USBSerial)
		}
		if dev.Host != "" && strings.EqualFold(dev.Host, sel) {
			if dev.USBSerial != "" {
				return config.SanitizeID(dev.USBSerial)
			}
			return config.SanitizeID(alias)
		}
	}
	return config.SanitizeID(sel)
}

// ResolveDevice selects the best live transport and canonical ID for selector (alias, serial, transport, or empty default).
func ResolveDevice(ctx context.Context, runner Runner, cfg config.Config, selector string) (DeviceInfo, error) {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		sel = cfg.Default
	}
	devices, err := ListDevices(ctx, runner, cfg)
	if err != nil {
		return DeviceInfo{}, err
	}

	if d, ok := findMatchingDevice(devices, cfg, sel); ok && d.State == "device" {
		return d, nil
	}

	// Attempt mDNS TLS auto-connect if available, then configured host:tcp_port.
	if err := tryAutoConnect(ctx, runner, cfg, sel); err == nil {
		if devices, err = ListDevices(ctx, runner, cfg); err == nil {
			if d, ok := findMatchingDevice(devices, cfg, sel); ok && d.State == "device" {
				return d, nil
			}
		}
	}

	if sel != "" {
		return DeviceInfo{}, fmt.Errorf("no online Android device matched %q", sel)
	}
	if len(devices) == 0 {
		return DeviceInfo{}, errorsNoDevice()
	}
	for _, d := range devices {
		if d.State != "device" {
			return DeviceInfo{}, fmt.Errorf("device %s (%s) is in state %q; unlock screen or accept USB debugging prompt", d.CanonicalID, d.PreferredTransport, d.State)
		}
	}
	return DeviceInfo{}, errorsNoDevice()
}

func errorsNoDevice() error {
	return fmt.Errorf("no online Android devices found; plug in via USB or connect wirelessly")
}

func findMatchingDevice(devices []DeviceInfo, cfg config.Config, sel string) (DeviceInfo, bool) {
	if sel == "" {
		if len(devices) == 1 {
			return devices[0], true
		}
		for _, d := range devices {
			if d.State == "device" {
				return d, true
			}
		}
		return DeviceInfo{}, false
	}
	hint := CanonicalHint(cfg, sel)
	for _, d := range devices {
		if d.Alias == sel || d.CanonicalID == hint || d.CanonicalID == config.SanitizeID(sel) {
			return d, true
		}
		for _, t := range d.Transports {
			if t.Transport == sel {
				return d, true
			}
		}
	}
	return DeviceInfo{}, false
}

func splitHostPortLoose(s string) (host, port string, hasPort bool) {
	if strings.HasPrefix(s, "[") {
		if end := strings.Index(s, "]"); end > 0 {
			h := s[1:end]
			rest := s[end+1:]
			if strings.HasPrefix(rest, ":") && len(rest) > 1 {
				return h, rest[1:], true
			}
			return h, "", false
		}
	}
	if strings.Count(s, ":") == 1 {
		h, p, ok := strings.Cut(s, ":")
		if ok && h != "" && p != "" {
			return h, p, true
		}
	}
	return s, "", false
}
