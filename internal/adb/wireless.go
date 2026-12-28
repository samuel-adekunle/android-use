package adb

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/samuel-adekunle/android-use/internal/config"
)

// ResolveConnectEndpoint translates alias, alias:port, or raw host:port into host:port.
func ResolveConnectEndpoint(cfg config.Config, target string) (string, error) {
	t := strings.TrimSpace(target)
	if t == "" {
		t = cfg.Default
	}
	if t == "" {
		return "", fmt.Errorf("target is required (alias, alias:port, or host:port)")
	}
	if dev, ok := cfg.Devices[t]; ok {
		if dev.Host == "" {
			return "", fmt.Errorf("device alias %q has no host configured in devices.json", t)
		}
		port := dev.TCPPort
		if port <= 0 {
			port = config.DefaultTCPPort
		}
		return net.JoinHostPort(dev.Host, strconv.Itoa(port)), nil
	}
	host, port, hasPort := splitHostPortLoose(t)
	if hasPort {
		if _, err := strconv.Atoi(port); err != nil {
			return "", fmt.Errorf("invalid port in %q: %w", t, err)
		}
		if dev, ok := cfg.Devices[host]; ok {
			if dev.Host == "" {
				return "", fmt.Errorf("device alias %q has no host configured in devices.json", host)
			}
			return net.JoinHostPort(dev.Host, port), nil
		}
		return net.JoinHostPort(host, port), nil
	}
	return "", fmt.Errorf("cannot resolve %q: use a configured alias, alias:port, or host:port", t)
}

// ParseAvahiBrowseOutput parses `avahi-browse -rpt _adb-tls-connect._tcp` resolved lines into MDNSService entries.
func ParseAvahiBrowseOutput(out string) []MDNSService {
	var services []MDNSService
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "=;") {
			continue
		}
		fields := strings.Split(line, ";")
		if len(fields) < 9 {
			continue
		}
		name := strings.TrimSpace(fields[3])
		svcType := strings.TrimSpace(fields[4])
		ip := strings.TrimSpace(fields[7])
		port := strings.TrimSpace(fields[8])
		if name == "" || ip == "" || port == "" {
			continue
		}
		endpoint := net.JoinHostPort(ip, port)
		key := name + "|" + endpoint
		if seen[key] {
			continue
		}
		seen[key] = true
		services = append(services, MDNSService{
			Name:     name,
			Service:  svcType,
			Endpoint: endpoint,
		})
	}
	return services
}

// ListMDNSServices queries `adb mdns services`, falling back to `avahi-browse` when adb lacks built-in mDNS support.
func ListMDNSServices(ctx context.Context, runner Runner) ([]MDNSService, error) {
	out, _, err := runner.Run(ctx, "mdns", "services")
	if err == nil {
		return ParseMDNSServices(string(out)), nil
	}
	if avahiPath, lookErr := exec.LookPath("avahi-browse"); lookErr == nil {
		actx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		avahiOut, avahiErr := exec.CommandContext(actx, avahiPath, "-rpt", "_adb-tls-connect._tcp").Output()
		if avahiErr == nil {
			return ParseAvahiBrowseOutput(string(avahiOut)), nil
		}
	}
	return nil, err
}

// Pair executes Android 11+ wireless debugging pairing (`adb pair <host:port> <code>`).
func Pair(ctx context.Context, runner Runner, hostPort, code string) (string, error) {
	hp := strings.TrimSpace(hostPort)
	c := strings.TrimSpace(code)
	if hp == "" || c == "" {
		return "", fmt.Errorf("host:port and 6-digit pairing code are required")
	}
	out, _, err := runner.Run(ctx, "pair", hp, c)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Connect connects to alias, alias:port, or host:port over TCP/TLS ADB.
func Connect(ctx context.Context, runner Runner, cfg config.Config, target string) (string, error) {
	endpoint, err := ResolveConnectEndpoint(cfg, target)
	if err != nil {
		return "", err
	}
	out, _, err := runner.Run(ctx, "connect", endpoint)
	msg := strings.TrimSpace(string(out))
	if err != nil {
		return msg, err
	}
	if strings.Contains(strings.ToLower(msg), "failed to connect") || strings.Contains(strings.ToLower(msg), "unable to connect") {
		return msg, fmt.Errorf("%s", msg)
	}
	return msg, nil
}

// Disconnect disconnects a TCP/TLS transport (or all if target is empty).
func Disconnect(ctx context.Context, runner Runner, cfg config.Config, target string) (string, error) {
	if strings.TrimSpace(target) == "" {
		out, _, err := runner.Run(ctx, "disconnect")
		return strings.TrimSpace(string(out)), err
	}
	endpoint, err := ResolveConnectEndpoint(cfg, target)
	if err != nil {
		endpoint = strings.TrimSpace(target)
	}
	out, _, err := runner.Run(ctx, "disconnect", endpoint)
	return strings.TrimSpace(string(out)), err
}

// WirelessArm switches adbd on target to listen on TCP port (default 5555) and connects via configured host if known.
func WirelessArm(ctx context.Context, runner Runner, cfg config.Config, selector string, port int) (string, error) {
	if port <= 0 {
		port = config.DefaultTCPPort
	}
	dev, err := ResolveDevice(ctx, runner, cfg, selector)
	if err != nil {
		return "", err
	}
	out, _, err := runner.Run(ctx, "-s", dev.PreferredTransport, "tcpip", strconv.Itoa(port))
	if err != nil {
		return "", err
	}
	msg := strings.TrimSpace(string(out))
	var host string
	if dev.Alias != "" {
		host = cfg.Devices[dev.Alias].Host
	}
	if host == "" && dev.PreferredKind == TransportTCP {
		host, _, _ = splitHostPortLoose(dev.PreferredTransport)
	}
	if host == "" {
		return msg, nil
	}
	endpoint := net.JoinHostPort(host, strconv.Itoa(port))
	// Brief wait for adbd to restart on TCP port before connecting.
	select {
	case <-time.After(1200 * time.Millisecond):
	case <-ctx.Done():
		return msg, ctx.Err()
	}
	cout, _, cerr := runner.Run(ctx, "connect", endpoint)
	if cerr != nil {
		return fmt.Sprintf("%s; armed tcpip %d but connect %s failed: %v", msg, port, endpoint, cerr), nil
	}
	return fmt.Sprintf("%s; %s", msg, strings.TrimSpace(string(cout))), nil
}

// WirelessDisarm returns adbd to USB-only mode; immediate TCP EOF on `adb usb` is treated as expected success.
func WirelessDisarm(ctx context.Context, runner Runner, cfg config.Config, selector string) (string, error) {
	dev, err := ResolveDevice(ctx, runner, cfg, selector)
	if err != nil {
		return "", err
	}
	isTCP := dev.PreferredKind == TransportTCP || dev.PreferredKind == TransportMDNSTLS
	out, _, usbErr := runner.Run(ctx, "-s", dev.PreferredTransport, "usb")
	var notes []string
	if msg := strings.TrimSpace(string(out)); msg != "" {
		notes = append(notes, msg)
	}
	if usbErr != nil {
		lower := strings.ToLower(usbErr.Error())
		expectedDrop := isTCP && (strings.Contains(lower, "eof") ||
			strings.Contains(lower, "closed") ||
			strings.Contains(lower, "reset") ||
			strings.Contains(lower, "offline") ||
			strings.Contains(lower, "broken pipe") ||
			strings.Contains(lower, "no devices"))
		if !expectedDrop {
			return "", usbErr
		}
		notes = append(notes, "adbd restarted in USB mode (TCP socket dropped as expected)")
	}
	for _, t := range dev.Transports {
		if t.Kind == TransportTCP || t.Kind == TransportMDNSTLS {
			_, _, _ = runner.Run(ctx, "disconnect", t.Transport)
			notes = append(notes, "disconnected "+t.Transport)
		}
	}
	if dev.Alias != "" {
		if dc := cfg.Devices[dev.Alias]; dc.Host != "" {
			port := dc.TCPPort
			if port <= 0 {
				port = config.DefaultTCPPort
			}
			ep := net.JoinHostPort(dc.Host, strconv.Itoa(port))
			_, _, _ = runner.Run(ctx, "disconnect", ep)
		}
	}
	if len(notes) == 0 {
		return "disarmed (USB-only mode)", nil
	}
	return strings.Join(notes, "; "), nil
}

func tryAutoConnect(ctx context.Context, runner Runner, cfg config.Config, sel string) error {
	// 1. Try mDNS TLS services discovered on LAN.
	if services, err := ListMDNSServices(ctx, runner); err == nil {
		for _, svc := range services {
			if svc.Service != "_adb-tls-connect._tcp" || svc.Endpoint == "" {
				continue
			}
			if sel != "" {
				hint := CanonicalHint(cfg, sel)
				dev := cfg.Devices[sel]
				matchesService := dev.MDNSService != "" && strings.Contains(svc.Name, dev.MDNSService)
				matchesSerial := ExtractMDNSSerial(svc.Name) == hint
				if !matchesService && !matchesSerial {
					continue
				}
			}
			if out, _, err := runner.Run(ctx, "connect", svc.Endpoint); err == nil && !strings.Contains(strings.ToLower(string(out)), "failed") {
				return nil
			}
		}
	}
	// 2. Try configured host:tcp_port if selector names a known alias (or default).
	target := sel
	if target == "" {
		target = cfg.Default
	}
	if dev, ok := cfg.Devices[target]; ok && dev.Host != "" {
		port := dev.TCPPort
		if port <= 0 {
			port = config.DefaultTCPPort
		}
		ep := net.JoinHostPort(dev.Host, strconv.Itoa(port))
		out, _, err := runner.Run(ctx, "connect", ep)
		if err == nil && !strings.Contains(strings.ToLower(string(out)), "failed") && !strings.Contains(strings.ToLower(string(out)), "unable") {
			return nil
		}
	}
	return fmt.Errorf("auto-connect unavailable for %q", sel)
}
