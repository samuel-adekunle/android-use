package adb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	ADBKeyboardIME = "com.android.adbkeyboard/.AdbIME"
)

var (
	wmSizeRe = regexp.MustCompile(`(\d+)x(\d+)`)

	keyCodeAliases = map[string]string{
		"HOME":        "3",
		"BACK":        "4",
		"CALL":        "5",
		"ENDCALL":     "6",
		"UP":          "19",
		"DOWN":        "20",
		"LEFT":        "21",
		"RIGHT":       "22",
		"CENTER":      "23",
		"VOLUME_UP":   "24",
		"VOL_UP":      "24",
		"VOLUME_DOWN": "25",
		"VOL_DOWN":    "25",
		"POWER":       "26",
		"CAMERA":      "27",
		"CLEAR":       "28",
		"TAB":         "61",
		"SPACE":       "62",
		"ENTER":       "66",
		"DEL":         "67",
		"BACKSPACE":   "67",
		"MENU":        "82",
		"SEARCH":      "84",
		"MEDIA_PLAY":  "126",
		"MEDIA_PAUSE": "127",
		"ESCAPE":      "111",
		"ESC":         "111",
		"MOVE_HOME":   "122",
		"MOVE_END":    "123",
		"RECENTS":     "187",
		"APP_SWITCH":  "187",
		"WAKEUP":      "224",
		"SLEEP":       "223",
		"PASTE":       "279",
		"DELETE":      "112",
		"FORWARD_DEL": "112",
	}
)

// ScreenState reports whether the Android display is awake and keyguard-locked.
type ScreenState struct {
	Awake  bool   `json:"awake"`
	Locked bool   `json:"locked"`
	Raw    string `json:"raw,omitempty"`
}

// CheckScreenState inspects wakefulness and lockscreen status without mutating the device.
func CheckScreenState(ctx context.Context, runner Runner, transport string) ScreenState {
	out, _, err := ShellExec(ctx, runner, transport, "sh", "-c", "dumpsys power | grep -E 'mWakefulness=' | head -n 2; dumpsys window | grep -E 'isStatusBarKeyguard|mShowingLockscreen|mDreamingLockscreen|KeyguardShowing' | head -n 4")
	if err != nil {
		return ScreenState{Awake: true, Locked: false}
	}
	raw := strings.TrimSpace(out)
	awake := true
	if strings.Contains(raw, "mWakefulness=Asleep") || strings.Contains(raw, "mWakefulness=Dozing") {
		awake = false
	}
	locked := strings.Contains(raw, "isStatusBarKeyguard=true") ||
		strings.Contains(raw, "mShowingLockscreen=true") ||
		strings.Contains(raw, "mDreamingLockscreen=true") ||
		strings.Contains(raw, "KeyguardShowing=true")
	return ScreenState{Awake: awake, Locked: locked, Raw: raw}
}

// ScreenSize returns the current display width and height in pixels via `wm size`.
func ScreenSize(ctx context.Context, runner Runner, transport string) (int, int, error) {
	out, _, err := ShellExec(ctx, runner, transport, "wm", "size")
	if err != nil {
		return 0, 0, err
	}
	// Prefer "Override size:" when present over "Physical size:".
	lines := strings.Split(out, "\n")
	var width, height int
	for _, line := range lines {
		if m := wmSizeRe.FindStringSubmatch(line); len(m) == 3 {
			w, _ := strconv.Atoi(m[1])
			h, _ := strconv.Atoi(m[2])
			if w > 0 && h > 0 {
				width, height = w, h
				if strings.Contains(strings.ToLower(line), "override") {
					return width, height, nil
				}
			}
		}
	}
	if width > 0 && height > 0 {
		return width, height, nil
	}
	return 0, 0, fmt.Errorf("could not parse display size from %q", strings.TrimSpace(out))
}

// Tap sends a tap or long press at pixel coordinates (x, y).
func Tap(ctx context.Context, runner Runner, transport string, x, y int, longPress bool) error {
	if x < 0 || y < 0 {
		return fmt.Errorf("invalid tap coordinates (%d, %d)", x, y)
	}
	sx := strconv.Itoa(x)
	sy := strconv.Itoa(y)
	if longPress {
		_, _, err := ShellExec(ctx, runner, transport, "input", "swipe", sx, sy, sx, sy, "650")
		return err
	}
	_, _, err := ShellExec(ctx, runner, transport, "input", "tap", sx, sy)
	return err
}

// Swipe sends a swipe gesture between coordinates or computed from a named direction.
func Swipe(ctx context.Context, runner Runner, transport string, direction string, x1, y1, x2, y2, durationMS int) error {
	if durationMS <= 0 {
		durationMS = 300
	}
	if direction != "" {
		w, h, err := ScreenSize(ctx, runner, transport)
		if err != nil {
			w, h = 1080, 2400
		}
		cx := w / 2
		cy := h / 2
		switch strings.ToLower(strings.TrimSpace(direction)) {
		case "up":
			x1, y1, x2, y2 = cx, int(float64(h)*0.75), cx, int(float64(h)*0.25)
		case "down":
			x1, y1, x2, y2 = cx, int(float64(h)*0.25), cx, int(float64(h)*0.75)
		case "left":
			x1, y1, x2, y2 = int(float64(w)*0.82), cy, int(float64(w)*0.18), cy
		case "right":
			x1, y1, x2, y2 = int(float64(w)*0.18), cy, int(float64(w)*0.82), cy
		default:
			return fmt.Errorf("invalid swipe direction %q (expected up, down, left, or right)", direction)
		}
	}
	_, _, err := ShellExec(ctx, runner, transport, "input", "swipe",
		strconv.Itoa(x1), strconv.Itoa(y1),
		strconv.Itoa(x2), strconv.Itoa(y2),
		strconv.Itoa(durationMS),
	)
	return err
}

// Key sends an Android keyevent by name (e.g., BACK, HOME, ENTER) or numeric keycode.
func Key(ctx context.Context, runner Runner, transport string, key string) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return errors.New("key must not be empty")
	}
	upper := strings.ToUpper(k)
	code := k
	if mapped, ok := keyCodeAliases[upper]; ok {
		code = mapped
	} else if !strings.HasPrefix(upper, "KEYCODE_") {
		if _, err := strconv.Atoi(k); err != nil {
			code = "KEYCODE_" + upper
		}
	} else {
		code = upper
	}
	if !regexp.MustCompile(`^[A-Z0-9_]+$`).MatchString(code) {
		return fmt.Errorf("invalid key %q", key)
	}
	_, _, err := ShellExec(ctx, runner, transport, "input", "keyevent", code)
	return err
}

// ClearFocusedField attempts to select all text in the focused input and delete it.
func ClearFocusedField(ctx context.Context, runner Runner, transport string) error {
	// KEYCODE_CTRL_LEFT=113 + KEYCODE_A=29 via modern `input keycombination`, fallback to repeated DEL if unsupported.
	if _, _, err := ShellExec(ctx, runner, transport, "input", "keycombination", "113", "29"); err == nil {
		_, _, err = ShellExec(ctx, runner, transport, "input", "keyevent", "67")
		return err
	}
	if _, _, err := ShellExec(ctx, runner, transport, "input", "keyevent", "123"); err != nil {
		return err
	}
	args := []string{"input", "keyevent"}
	for i := 0; i < 40; i++ {
		args = append(args, "67")
	}
	_, _, err := ShellExec(ctx, runner, transport, args...)
	return err
}

// IsSafeFastASCII returns true when s contains only printable ASCII (0x20..0x7E, excluding '%')
// plus optional CR/LF newlines that can be emitted via POSIX-quoted `input text` and KEYCODE_ENTER.
func IsSafeFastASCII(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\n' || c == '\r' {
			continue
		}
		if c < 0x20 || c > 0x7e {
			return false
		}
		// `%` is interpreted by Android `input text` (`%s` -> space).
		if c == '%' {
			return false
		}
	}
	return true
}

// TypeText uses POSIX-quoted `input text` (with newline splitting via KEYCODE_ENTER) for safe ASCII,
// or ADBKeyboard (ADB_INPUT_B64) with crash-safe IME restore for non-ASCII UTF-8 or `%`.
func TypeText(ctx context.Context, runner Runner, runtimeDir, transport, canonicalID, text string, clearFirst, submit bool) (string, error) {
	if clearFirst {
		if err := ClearFocusedField(ctx, runner, transport); err != nil {
			return "", fmt.Errorf("clear field: %w", err)
		}
	}
	method := "none"
	if text != "" {
		if IsSafeFastASCII(text) {
			normalized := strings.ReplaceAll(text, "\r\n", "\n")
			normalized = strings.ReplaceAll(normalized, "\r", "\n")
			lines := strings.Split(normalized, "\n")
			for idx, line := range lines {
				if line != "" {
					encoded := strings.ReplaceAll(line, " ", "%s")
					if _, _, err := ShellExec(ctx, runner, transport, "input", "text", encoded); err != nil {
						return "", fmt.Errorf("input text: %w", err)
					}
				}
				if idx < len(lines)-1 {
					if err := Key(ctx, runner, transport, "ENTER"); err != nil {
						return "", fmt.Errorf("newline enter: %w", err)
					}
				}
			}
			method = "input_text"
		} else {
			if err := typeViaADBKeyboard(ctx, runner, runtimeDir, transport, canonicalID, text); err != nil {
				return "", err
			}
			method = "adb_keyboard"
		}
	}
	if submit {
		if err := Key(ctx, runner, transport, "ENTER"); err != nil {
			return method, fmt.Errorf("submit enter: %w", err)
		}
	}
	return method, nil
}

func typeViaADBKeyboard(ctx context.Context, runner Runner, runtimeDir, transport, canonicalID, text string) error {
	// Check if ADBKeyboard is installed.
	imeList, _, err := ShellExec(ctx, runner, transport, "ime", "list", "-a", "-s")
	if err != nil {
		return fmt.Errorf("list IMEs: %w", err)
	}
	if !strings.Contains(imeList, ADBKeyboardIME) {
		return errors.New("non-ASCII UTF-8 or '%' text requires ADBKeyboard (com.android.adbkeyboard/.AdbIME); note that Android Advanced Protection blocks ADB APK sideloading (INSTALL_FAILED_VERIFICATION_FAILURE)")
	}

	// Query active IME dynamically (never hardcode Gboard).
	priorOut, _, err := ShellExec(ctx, runner, transport, "settings", "get", "secure", "default_input_method")
	if err != nil {
		return fmt.Errorf("query current IME: %w", err)
	}
	priorIME := strings.TrimSpace(priorOut)
	if priorIME == "null" {
		priorIME = ""
	}
	needSwitch := priorIME != ADBKeyboardIME
	if needSwitch && priorIME != "" {
		if err := SaveDirtyState(runtimeDir, DeviceDirtyState{
			CanonicalID: canonicalID,
			PriorIME:    priorIME,
		}); err != nil {
			return fmt.Errorf("persist prior IME before switching: %w", err)
		}
	}

	restore := func() {
		if !needSwitch || priorIME == "" {
			return
		}
		restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = EnsureRestored(restoreCtx, runner, runtimeDir, transport, canonicalID)
	}

	if needSwitch {
		_, _, _ = ShellExec(ctx, runner, transport, "ime", "enable", ADBKeyboardIME)
		if _, _, err := ShellExec(ctx, runner, transport, "ime", "set", ADBKeyboardIME); err != nil {
			restore()
			return fmt.Errorf("activate ADBKeyboard IME: %w", err)
		}
		select {
		case <-time.After(120 * time.Millisecond):
		case <-ctx.Done():
			restore()
			return ctx.Err()
		}
	}

	b64 := base64.StdEncoding.EncodeToString([]byte(text))
	_, _, bcastErr := ShellExec(ctx, runner, transport, "am", "broadcast", "-a", "ADB_INPUT_B64", "--es", "msg", b64)
	select {
	case <-time.After(150 * time.Millisecond):
	case <-ctx.Done():
		restore()
		if bcastErr != nil {
			return bcastErr
		}
		return ctx.Err()
	}
	restore()
	if bcastErr != nil {
		return fmt.Errorf("ADBKeyboard broadcast failed: %w", bcastErr)
	}
	return nil
}

// Launch starts an app by package, explicit component, or view intent URI.
func Launch(ctx context.Context, runner Runner, transport, pkg, activity, uri string) (string, error) {
	pkg = strings.TrimSpace(pkg)
	activity = strings.TrimSpace(activity)
	uri = strings.TrimSpace(uri)
	switch {
	case uri != "":
		if pkg != "" {
			if err := ValidatePackageName(pkg); err != nil {
				return "", err
			}
			out, _, err := ShellExec(ctx, runner, transport, "am", "start", "-a", "android.intent.action.VIEW", "-d", uri, "-p", pkg)
			return strings.TrimSpace(out), err
		}
		out, _, err := ShellExec(ctx, runner, transport, "am", "start", "-a", "android.intent.action.VIEW", "-d", uri)
		return strings.TrimSpace(out), err
	case pkg != "" && activity != "":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		comp := pkg + "/" + activity
		if err := ValidateComponentName(comp); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "am", "start", "-n", comp)
		return strings.TrimSpace(out), err
	case pkg != "":
		if err := ValidatePackageName(pkg); err != nil {
			return "", err
		}
		out, _, err := ShellExec(ctx, runner, transport, "monkey", "-p", pkg, "-c", "android.intent.category.LAUNCHER", "1")
		return strings.TrimSpace(out), err
	default:
		return "", errors.New("specify package or uri to launch")
	}
}
