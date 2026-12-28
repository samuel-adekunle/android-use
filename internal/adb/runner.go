package adb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultTimeout    = 15 * time.Second
	MaxOutputBytes    = 64 * 1024
	MaxScreenshotSize = 32 * 1024 * 1024
)

var (
	packageNameRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
	settingKeyRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	componentNameRe = regexp.MustCompile(`^[A-Za-z0-9_.$/-]+$`)
	imeIDRe         = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)
)

// Runner executes adb commands with timeouts and mockable IO.
type Runner interface {
	Run(ctx context.Context, args ...string) (stdout, stderr []byte, err error)
	RunRaw(ctx context.Context, maxBytes int64, args ...string) (stdout []byte, err error)
}

// ExecRunner invokes the real adb binary.
type ExecRunner struct {
	Binary string
}

// ResolveADBBinary locates adb via ANDROID_USE_ADB, PATH, and common profile paths.
func ResolveADBBinary() string {
	if p := strings.TrimSpace(os.Getenv("ANDROID_USE_ADB")); p != "" {
		return p
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		nixPath := filepath.Join(home, ".nix-profile", "bin", "adb")
		if _, err := os.Stat(nixPath); err == nil {
			return nixPath
		}
	}
	return "adb"
}

// NewExecRunner constructs an ExecRunner pointing to the resolved adb binary.
func NewExecRunner() *ExecRunner {
	return &ExecRunner{Binary: ResolveADBBinary()}
}

// Run executes adb with args and captures stdout and stderr.
func (r *ExecRunner) Run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	bin := r.Binary
	if bin == "" {
		bin = ResolveADBBinary()
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return stdout.Bytes(), stderr.Bytes(), fmt.Errorf("adb %s: %w (%s)", strings.Join(args, " "), err, msg)
		}
		return stdout.Bytes(), stderr.Bytes(), fmt.Errorf("adb %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), stderr.Bytes(), nil
}

// RunRaw executes adb and reads up to maxBytes of raw stdout without interleaving stderr.
func (r *ExecRunner) RunRaw(ctx context.Context, maxBytes int64, args ...string) ([]byte, error) {
	bin := r.Binary
	if bin == "" {
		bin = ResolveADBBinary()
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("adb stdout pipe: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("adb start %s: %w", strings.Join(args, " "), err)
	}
	var reader io.Reader = stdoutPipe
	if maxBytes > 0 {
		reader = io.LimitReader(stdoutPipe, maxBytes+1)
	}
	data, readErr := io.ReadAll(reader)
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		return nil, fmt.Errorf("adb %s output exceeded %d bytes", strings.Join(args, " "), maxBytes)
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, fmt.Errorf("adb read %s: %w", strings.Join(args, " "), readErr)
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("adb %s: %w (%s)", strings.Join(args, " "), waitErr, msg)
		}
		return nil, fmt.Errorf("adb %s: %w", strings.Join(args, " "), waitErr)
	}
	return data, nil
}

// ShellQuote wraps s in POSIX single quotes so Android mksh treats it as a single literal argument.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// BuildShellCommand quotes every element of argv and joins them into one safe remote shell command string.
func BuildShellCommand(argv ...string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = ShellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

// ShellExec executes a structured command on the target transport with every argument POSIX single-quoted.
func ShellExec(ctx context.Context, runner Runner, transport string, argv ...string) (string, string, error) {
	if len(argv) == 0 {
		return "", "", errors.New("empty shell command")
	}
	cmdStr := BuildShellCommand(argv...)
	args := []string{"-s", transport, "shell", cmdStr}
	stdout, stderr, err := runner.Run(ctx, args...)
	return string(stdout), string(stderr), err
}

// ShellExecRaw runs a quoted remote command via exec-out and returns raw bytes up to maxBytes.
func ShellExecRaw(ctx context.Context, runner Runner, transport string, maxBytes int64, argv ...string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty exec-out command")
	}
	cmdStr := BuildShellCommand(argv...)
	return runner.RunRaw(ctx, maxBytes, "-s", transport, "exec-out", cmdStr)
}

// ValidatePackageName ensures pkg matches a strict Android package identifier.
func ValidatePackageName(pkg string) error {
	if !packageNameRe.MatchString(pkg) {
		return fmt.Errorf("invalid Android package name %q", pkg)
	}
	return nil
}

// ValidateSettingNamespace ensures ns is one of system, secure, or global.
func ValidateSettingNamespace(ns string) error {
	switch ns {
	case "system", "secure", "global":
		return nil
	default:
		return fmt.Errorf("invalid settings namespace %q (expected system, secure, or global)", ns)
	}
}

// ValidateSettingKey ensures key contains only safe identifier characters.
func ValidateSettingKey(key string) error {
	if !settingKeyRe.MatchString(key) {
		return fmt.Errorf("invalid settings key %q", key)
	}
	return nil
}

// ValidateComponentName ensures component matches package/activity characters.
func ValidateComponentName(comp string) error {
	if !componentNameRe.MatchString(comp) {
		return fmt.Errorf("invalid component name %q", comp)
	}
	return nil
}

// ValidateIMEID ensures an IME identifier has no shell-special characters.
func ValidateIMEID(ime string) error {
	if !imeIDRe.MatchString(ime) {
		return fmt.Errorf("invalid IME identifier %q", ime)
	}
	return nil
}

// ValidateAndroidPath rejects empty paths, NUL bytes, and newlines.
func ValidateAndroidPath(p string) error {
	if strings.TrimSpace(p) == "" {
		return errors.New("remote path must not be empty")
	}
	if strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("invalid remote path %q: contains control character", p)
	}
	return nil
}

// TruncateOutput caps text output at maxBytes and appends a truncation marker if needed.
func TruncateOutput(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + fmt.Sprintf("\n... [truncated, total %d bytes]", len(s))
}
