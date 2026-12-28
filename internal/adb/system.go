package adb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MaxPullPushBytes = 100 * 1024 * 1024

// NotificationSummary holds parsed notification metadata (and optional body text when includeText is true).
type NotificationSummary struct {
	Key     string `json:"key,omitempty"`
	Package string `json:"package"`
	Channel string `json:"channel,omitempty"`
	Ongoing bool   `json:"ongoing,omitempty"`
	Title   string `json:"title,omitempty"`
	Text    string `json:"text,omitempty"`
}

// SystemInfoReport summarizes key device health, storage, and network state.
type SystemInfoReport struct {
	Model       string      `json:"model,omitempty"`
	Android     string      `json:"android_release,omitempty"`
	SDK         string      `json:"sdk,omitempty"`
	Build       string      `json:"build_fingerprint,omitempty"`
	Battery     string      `json:"battery,omitempty"`
	Storage     string      `json:"storage_data,omitempty"`
	IPAddresses string      `json:"ip_addresses,omitempty"`
	Screen      ScreenState `json:"screen"`
}

// Packages executes package inspection and management commands.
func Packages(ctx context.Context, runner Runner, transport, action, pkg, filter string) (string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "list"
	}
	switch act {
	case "list":
		argv := []string{"pm", "list", "packages"}
		switch strings.ToLower(strings.TrimSpace(filter)) {
		case "user", "third_party", "3":
			argv = append(argv, "-3")
		case "system", "s":
			argv = append(argv, "-s")
		case "disabled", "d":
			argv = append(argv, "-d")
		case "enabled", "e":
			argv = append(argv, "-e")
		case "", "all":
		default:
			return "", fmt.Errorf("invalid packages filter %q (expected all, user, system, disabled, or enabled)", filter)
		}
		out, _, err := ShellExec(ctx, runner, transport, argv...)
		if err != nil {
			return "", err
		}
		return TruncateOutput(strings.TrimSpace(out), MaxOutputBytes), nil
	case "info":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "sh", "-c",
			fmt.Sprintf("dumpsys package %s | grep -E 'versionName=|versionCode=|firstInstallTime=|lastUpdateTime=|enabled=|dataDir=' | head -n 20", ShellQuote(pkg)))
		return strings.TrimSpace(out), err
	case "trim_caches":
		out, _, err := ShellExec(ctx, runner, transport, "pm", "trim-caches", "999G")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(out) == "" {
			return "trimmed app caches", nil
		}
		return strings.TrimSpace(out), nil
	case "force_stop":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		_, _, err := ShellExec(ctx, runner, transport, "am", "force-stop", pkg)
		return "force-stopped " + pkg, err
	case "clear_data":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "pm", "clear", pkg)
		return strings.TrimSpace(out), err
	case "disable":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "pm", "disable-user", "--user", "0", pkg)
		return strings.TrimSpace(out), err
	case "enable":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "pm", "enable", pkg)
		return strings.TrimSpace(out), err
	case "uninstall":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "pm", "uninstall", "--user", "0", pkg)
		return strings.TrimSpace(out), err
	default:
		return "", fmt.Errorf("invalid packages action %q", action)
	}
}

var (
	notifRecordRe  = regexp.MustCompile(`NotificationRecord\([^:]*:\s+pkg=([A-Za-z0-9._]+).*?key=([^ \)]+)`)
	notifChannelRe = regexp.MustCompile(`channel=([^ \)]+)`)
	notifTitleRe   = regexp.MustCompile(`android\.title=String \((.*)\)`)
	notifTextRe    = regexp.MustCompile(`android\.text=String \((.*)\)`)
)

// ParseNotifications parses `dumpsys notification` output while optionally redacting body text.
func ParseNotifications(raw string, includeText bool, packageFilter string) []NotificationSummary {
	var list []NotificationSummary
	var cur *NotificationSummary
	pkgFilter := strings.TrimSpace(packageFilter)

	flush := func() {
		if cur == nil {
			return
		}
		if pkgFilter == "" || strings.EqualFold(cur.Package, pkgFilter) {
			if !includeText {
				cur.Title = ""
				cur.Text = ""
			}
			list = append(list, *cur)
		}
		cur = nil
	}

	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if m := notifRecordRe.FindStringSubmatch(trim); len(m) == 3 {
			flush()
			cur = &NotificationSummary{
				Package: m[1],
				Key:     strings.TrimSuffix(m[2], ":"),
			}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.Contains(trim, "ONGOING_EVENT") || strings.Contains(trim, "isOngoing=true") {
			cur.Ongoing = true
		}
		if cur.Channel == "" {
			if m := notifChannelRe.FindStringSubmatch(trim); len(m) == 2 {
				cur.Channel = m[1]
			}
		}
		if includeText {
			if cur.Title == "" {
				if m := notifTitleRe.FindStringSubmatch(trim); len(m) == 2 {
					cur.Title = m[1]
				}
			}
			if cur.Text == "" {
				if m := notifTextRe.FindStringSubmatch(trim); len(m) == 2 {
					cur.Text = m[1]
				}
			}
		}
	}
	flush()
	return list
}

// Notifications lists active notifications (metadata-only unless includeText is true).
func Notifications(ctx context.Context, runner Runner, transport string, includeText bool, packageFilter string) ([]NotificationSummary, error) {
	argv := []string{"dumpsys", "notification"}
	if includeText {
		argv = append(argv, "--noredact")
	}
	out, _, err := ShellExec(ctx, runner, transport, argv...)
	if err != nil {
		return nil, err
	}
	return ParseNotifications(out, includeText, packageFilter), nil
}

// SystemInfo collects device specs, battery, storage, IPs, and wake/lock status.
func SystemInfo(ctx context.Context, runner Runner, transport string) (SystemInfoReport, error) {
	model, _, _ := ShellExec(ctx, runner, transport, "getprop", "ro.product.model")
	release, _, _ := ShellExec(ctx, runner, transport, "getprop", "ro.build.version.release")
	sdk, _, _ := ShellExec(ctx, runner, transport, "getprop", "ro.build.version.sdk")
	build, _, _ := ShellExec(ctx, runner, transport, "getprop", "ro.build.fingerprint")
	battery, _, _ := ShellExec(ctx, runner, transport, "sh", "-c", "dumpsys battery | grep -E 'level:|status:|temperature:|AC powered:|USB powered:|Wireless powered:'")
	storage, _, _ := ShellExec(ctx, runner, transport, "df", "-h", "/data")
	ips, _, _ := ShellExec(ctx, runner, transport, "sh", "-c", "ip -o addr show scope global 2>/dev/null | awk '{print $2, $4}'")
	screen := CheckScreenState(ctx, runner, transport)

	return SystemInfoReport{
		Model:       strings.TrimSpace(model),
		Android:     strings.TrimSpace(release),
		SDK:         strings.TrimSpace(sdk),
		Build:       strings.TrimSpace(build),
		Battery:     strings.TrimSpace(battery),
		Storage:     strings.TrimSpace(storage),
		IPAddresses: strings.TrimSpace(ips),
		Screen:      screen,
	}, nil
}

// Settings performs validated get/put/list calls across system, secure, or global namespaces.
func Settings(ctx context.Context, runner Runner, transport, action, namespace, key, value string) (string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "get"
	}
	if err := ValidateSettingNamespace(namespace); err != nil {
		return "", err
	}
	switch act {
	case "list":
		out, _, err := ShellExec(ctx, runner, transport, "settings", "list", namespace)
		return TruncateOutput(strings.TrimSpace(out), MaxOutputBytes), err
	case "get":
		if err := ValidateSettingKey(key); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "settings", "get", namespace, key)
		return strings.TrimSpace(out), err
	case "put":
		if err := ValidateSettingKey(key); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "settings", "put", namespace, key, value)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(out) == "" {
			return fmt.Sprintf("set %s/%s", namespace, key), nil
		}
		return strings.TrimSpace(out), nil
	default:
		return "", fmt.Errorf("invalid settings action %q (expected get, put, or list)", action)
	}
}

// Files performs list, pull, or push operations with path validation and size checks.
func Files(ctx context.Context, runner Runner, transport, action, remotePath, localPath string) (string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "list"
	}
	if err := ValidateAndroidPath(remotePath); err != nil {
		return "", err
	}
	switch act {
	case "list":
		out, _, err := ShellExec(ctx, runner, transport, "ls", "-la", remotePath)
		return TruncateOutput(strings.TrimSpace(out), MaxOutputBytes), err
	case "pull":
		if strings.TrimSpace(localPath) == "" {
			return "", errors.New("local_path is required for pull")
		}
		out, _, err := runner.Run(ctx, "-s", transport, "pull", remotePath, localPath)
		return strings.TrimSpace(string(out)), err
	case "push":
		if strings.TrimSpace(localPath) == "" {
			return "", errors.New("local_path is required for push")
		}
		info, err := os.Stat(localPath)
		if err != nil {
			return "", err
		}
		if info.Size() > MaxPullPushBytes {
			return "", fmt.Errorf("local file %s exceeds %d bytes limit", localPath, MaxPullPushBytes)
		}
		out, _, err := runner.Run(ctx, "-s", transport, "push", localPath, remotePath)
		return strings.TrimSpace(string(out)), err
	default:
		return "", fmt.Errorf("invalid files action %q (expected list, pull, or push)", action)
	}
}

// Shell executes a timeout-bounded raw shell command on the device with truncated output.
func Shell(ctx context.Context, runner Runner, transport, command string, timeoutSeconds int) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", errors.New("shell command must not be empty")
	}
	if timeoutSeconds <= 0 {
		timeoutSeconds = 15
	}
	if timeoutSeconds > 120 {
		timeoutSeconds = 120
	}
	tctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
	defer cancel()
	stdout, stderr, err := runner.Run(tctx, "-s", transport, "shell", command)
	var b strings.Builder
	b.Write(stdout)
	if len(stderr) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.Write(stderr)
	}
	out := TruncateOutput(strings.TrimSpace(b.String()), MaxOutputBytes)
	if err != nil {
		if out != "" {
			return out, fmt.Errorf("shell command failed (%s): %w", strconv.Itoa(timeoutSeconds)+"s", err)
		}
		return "", err
	}
	return out, nil
}
