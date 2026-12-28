package adb

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/samuel-adekunle/android-use/internal/config"
)

type fakeCall struct {
	args []string
}

type fakeRunner struct {
	calls   []fakeCall
	handler func(args []string) ([]byte, []byte, error)
	rawFn   func(args []string) ([]byte, error)
}

func (f *fakeRunner) Run(_ context.Context, args ...string) ([]byte, []byte, error) {
	f.calls = append(f.calls, fakeCall{args: append([]string(nil), args...)})
	if f.handler != nil {
		return f.handler(args)
	}
	return nil, nil, nil
}

func (f *fakeRunner) RunRaw(_ context.Context, _ int64, args ...string) ([]byte, error) {
	f.calls = append(f.calls, fakeCall{args: append([]string(nil), args...)})
	if f.rawFn != nil {
		return f.rawFn(args)
	}
	return nil, nil
}

func TestShellQuoteAndBuildCommand(t *testing.T) {
	got := BuildShellCommand("settings", "put", "global", "test_key", "a'b; $(id) `uname`")
	want := `'settings' 'put' 'global' 'test_key' 'a'\''b; $(id) ` + "`uname`" + `'`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestValidators(t *testing.T) {
	if err := ValidatePackageName("com.example.app"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := ValidatePackageName("com.example;rm -rf /"); err == nil {
		t.Fatal("expected error for malicious package name")
	}
	if err := ValidateSettingNamespace("secure"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := ValidateSettingNamespace("bad"); err == nil {
		t.Fatal("expected error for invalid namespace")
	}
	if err := ValidateAndroidPath("/sdcard/Download/a b.txt"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := ValidateAndroidPath("/sdcard/a\nb"); err == nil {
		t.Fatal("expected error for newline in path")
	}
}

func TestMultiTransportCanonicalDeduplication(t *testing.T) {
	ResetSerialCache()
	cfg := config.DefaultConfig()
	cfg.Default = "phone"
	cfg.Devices["phone"] = config.DeviceConfig{
		USBSerial: "ZX1G22ABC1",
		Host:      "10.0.0.5",
		TCPPort:   5555,
	}

	runner := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if len(args) >= 2 && args[0] == "devices" && args[1] == "-l" {
				return []byte(`List of devices attached
10.0.0.5:5555          device product:test model:Pixel_Test device:test transport_id:3
adb-ZX1G22ABC1-ab12CD._adb-tls-connect._tcp device product:test model:Pixel_Test device:test transport_id:2
ZX1G22ABC1             device usb:1-2 product:test model:Pixel_Test device:test transport_id:1
`), nil, nil
			}
			return nil, nil, nil
		},
	}

	devs, err := ListDevices(context.Background(), runner, cfg)
	if err != nil {
		t.Fatalf("ListDevices failed: %v", err)
	}
	if len(devs) != 1 {
		t.Fatalf("expected 1 deduplicated device, got %d: %+v", len(devs), devs)
	}
	d := devs[0]
	if d.CanonicalID != "ZX1G22ABC1" || d.Alias != "phone" {
		t.Fatalf("unexpected canonical/alias: %+v", d)
	}
	if d.PreferredTransport != "ZX1G22ABC1" || d.PreferredKind != TransportUSB {
		t.Fatalf("expected USB preferred, got %s (%s)", d.PreferredTransport, d.PreferredKind)
	}
	if len(d.Transports) != 3 {
		t.Fatalf("expected 3 transports attached, got %d", len(d.Transports))
	}
}

func TestResolveConnectEndpointAliasPort(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Devices["pixel"] = config.DeviceConfig{Host: "10.20.30.40", TCPPort: 5555}
	ep, err := ResolveConnectEndpoint(cfg, "pixel:39123")
	if err != nil || ep != "10.20.30.40:39123" {
		t.Fatalf("got (%q, %v), want 10.20.30.40:39123", ep, err)
	}
	ep2, err := ResolveConnectEndpoint(cfg, "pixel")
	if err != nil || ep2 != "10.20.30.40:5555" {
		t.Fatalf("got (%q, %v), want 10.20.30.40:5555", ep2, err)
	}
}

func TestWirelessDisarmTreatsTCPEOFAsSuccess(t *testing.T) {
	ResetSerialCache()
	cfg := config.DefaultConfig()
	cfg.Devices["pixel"] = config.DeviceConfig{USBSerial: "SER123", Host: "10.0.0.8", TCPPort: 5555}
	disconnected := false
	runner := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if len(args) >= 2 && args[0] == "devices" {
				return []byte("List of devices attached\n10.0.0.8:5555 device model:Pixel transport_id:4\n"), nil, nil
			}
			if len(args) == 3 && args[2] == "usb" {
				return nil, nil, errors.New("EOF")
			}
			if len(args) == 2 && args[0] == "disconnect" {
				disconnected = true
				return []byte("disconnected 10.0.0.8:5555"), nil, nil
			}
			return nil, nil, nil
		},
	}
	msg, err := WirelessDisarm(context.Background(), runner, cfg, "pixel")
	if err != nil {
		t.Fatalf("expected EOF on adb usb to succeed, got: %v", err)
	}
	if !disconnected || !strings.Contains(msg, "USB mode") {
		t.Fatalf("unexpected disarm result: %q (disconnected=%v)", msg, disconnected)
	}
}

func TestIsSafeFastASCII(t *testing.T) {
	for _, s := range []string{"Hello world 123", `say "hi"`, "a;b", "$HOME", "line1\nline2", "path/to/file?x=1&y=2"} {
		if !IsSafeFastASCII(s) {
			t.Fatalf("expected %q to use zero-APK POSIX-quoted input text", s)
		}
	}
	for _, s := range []string{"£45.50", "café", "100%", "tab\there"} {
		if IsSafeFastASCII(s) {
			t.Fatalf("expected %q to route to ADBKeyboard", s)
		}
	}
}

func TestTypeTextMultilineASCIIZeroAPK(t *testing.T) {
	var calls []string
	runner := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			calls = append(calls, strings.Join(args, " "))
			return nil, nil, nil
		},
	}
	method, err := TypeText(context.Background(), runner, t.TempDir(), "SER1", "SER1", "hello \"world\"\nline 2", false, false)
	if err != nil {
		t.Fatalf("TypeText failed: %v", err)
	}
	if method != "input_text" {
		t.Fatalf("expected input_text, got %q", method)
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "'input' 'keyevent' '66'") {
		t.Fatalf("expected KEYCODE_ENTER between lines, got:\n%s", joined)
	}
	if !strings.Contains(joined, `hello%s"world"`) {
		t.Fatalf("expected space-encoded quoted first line, got:\n%s", joined)
	}
}

func TestParseAvahiBrowseOutput(t *testing.T) {
	raw := `+;wlan0;IPv4;adb-SER123-ab12CD;_adb-tls-connect._tcp;local
=;wlan0;IPv4;adb-SER123-ab12CD;_adb-tls-connect._tcp;local;pixel.local;192.168.1.50;41235;
=;wlan0;IPv4;adb-SER123-ab12CD;_adb-tls-connect._tcp;local;pixel.local;192.168.1.50;41235;
`
	svcs := ParseAvahiBrowseOutput(raw)
	if len(svcs) != 1 {
		t.Fatalf("expected 1 deduplicated service, got %d: %+v", len(svcs), svcs)
	}
	if svcs[0].Name != "adb-SER123-ab12CD" || svcs[0].Endpoint != "192.168.1.50:41235" || svcs[0].Service != "_adb-tls-connect._tcp" {
		t.Fatalf("unexpected service: %+v", svcs[0])
	}
}

func TestTypeTextADBKeyboardAndRestore(t *testing.T) {
	dir := t.TempDir()
	var log []string
	runner := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			log = append(log, joined)
			if strings.Contains(joined, "'ime' 'list'") {
				return []byte("com.example.myime/.IME\n" + ADBKeyboardIME + "\n"), nil, nil
			}
			if strings.Contains(joined, "'settings' 'get' 'secure' 'default_input_method'") {
				return []byte("com.example.myime/.IME\n"), nil, nil
			}
			return nil, nil, nil
		},
	}

	method, err := TypeText(context.Background(), runner, dir, "SER1", "SER1", "£45.50 café\nline 2", false, false)
	if err != nil {
		t.Fatalf("TypeText failed: %v", err)
	}
	if method != "adb_keyboard" {
		t.Fatalf("expected adb_keyboard, got %q", method)
	}
	// Dirty state should be cleared after successful restore.
	st, err := LoadDirtyState(dir, "SER1")
	if err != nil || st != nil {
		t.Fatalf("expected dirty state cleared, got (%+v, %v)", st, err)
	}
	// Verify dynamic IME (not hardcoded Gboard) was restored.
	joinedAll := strings.Join(log, "\n")
	if !strings.Contains(joinedAll, "'ime' 'set' 'com.example.myime/.IME'") {
		t.Fatalf("expected prior IME restore, calls:\n%s", joinedAll)
	}
	if !strings.Contains(joinedAll, "ADB_INPUT_B64") {
		t.Fatalf("expected ADB_INPUT_B64 broadcast, calls:\n%s", joinedAll)
	}
}

func TestDirtyStateRecoveryOnNextCall(t *testing.T) {
	dir := t.TempDir()
	if err := SaveDirtyState(dir, DeviceDirtyState{CanonicalID: "SER9", PriorIME: "com.custom.ime/.Main"}); err != nil {
		t.Fatalf("SaveDirtyState: %v", err)
	}
	restored := false
	runner := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if strings.Contains(strings.Join(args, " "), "'ime' 'set' 'com.custom.ime/.Main'") {
				restored = true
			}
			return nil, nil, nil
		},
	}
	if err := EnsureRestored(context.Background(), runner, dir, "SER9", "SER9"); err != nil {
		t.Fatalf("EnsureRestored: %v", err)
	}
	if !restored {
		t.Fatal("expected prior IME to be restored")
	}
	if st, _ := LoadDirtyState(dir, "SER9"); st != nil {
		t.Fatalf("expected dirty file deleted, got %+v", st)
	}
}

func makePNG(t *testing.T, w, h int, fill color.RGBA, brightBorder bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := fill
			if brightBorder && (y < h/12 || y > h*11/12) {
				c = color.RGBA{R: 255, G: 255, B: 255, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestCaptureScreenshotFlagSecureAndDownscale(t *testing.T) {
	rawPNG := makePNG(t, 1080, 1920, color.RGBA{R: 0, G: 0, B: 0, A: 255}, true)
	runner := &fakeRunner{
		handler: func(args []string) ([]byte, []byte, error) {
			if strings.Contains(strings.Join(args, " "), "dumpsys window windows") {
				return []byte("mCurrentFocus=Window{abc u0 com.bank.app/Main}\nWindow{abc u0 com.bank.app/Main}\nfl=FLAG_SECURE 0x00002000\n"), nil, nil
			}
			return nil, nil, nil
		},
		rawFn: func(_ []string) ([]byte, error) {
			return rawPNG, nil
		},
	}
	res, err := CaptureScreenshot(context.Background(), runner, "SER1", 540, "jpeg")
	if err != nil {
		t.Fatalf("CaptureScreenshot: %v", err)
	}
	if res.Width != 540 || res.Height != 960 {
		t.Fatalf("expected downscaled 540x960, got %dx%d", res.Width, res.Height)
	}
	if res.MIMEType != "image/jpeg" {
		t.Fatalf("expected image/jpeg, got %q", res.MIMEType)
	}
	if !res.FlagSecureSuspected {
		t.Fatalf("expected FlagSecureSuspected=true, got %+v", res)
	}
}

func TestParseNotificationsRedaction(t *testing.T) {
	raw := `
  NotificationRecord(0x123: pkg=com.bank.otp user=UserHandle{0} id=1 tag=null key=0|com.bank.otp|1|null|1001: Notification(channel=alerts shortcut=null contentView=null))
    android.title=String (Security Code)
    android.text=String (Your code is 123456)
  NotificationRecord(0x456: pkg=com.example.chat user=UserHandle{0} id=2 tag=null key=0|com.example.chat|2|null|1002: Notification(channel=messages shortcut=null contentView=null))
    android.title=String (Alice)
    android.text=String (Hello)
`
	metaOnly := ParseNotifications(raw, false, "")
	if len(metaOnly) != 2 {
		t.Fatalf("expected 2 records, got %d", len(metaOnly))
	}
	if metaOnly[0].Title != "" || metaOnly[0].Text != "" {
		t.Fatalf("expected title/text redacted by default, got %+v", metaOnly[0])
	}
	if strings.HasSuffix(metaOnly[0].Key, ":") {
		t.Fatalf("expected trailing colon trimmed from notification key, got %q", metaOnly[0].Key)
	}
	full := ParseNotifications(raw, true, "com.bank.otp")
	if len(full) != 1 || full[0].Text != "Your code is 123456" {
		t.Fatalf("unexpected filtered full notifications: %+v", full)
	}
}
