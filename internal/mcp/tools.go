package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samuel-adekunle/android-use/internal/adb"
	"github.com/samuel-adekunle/android-use/internal/config"
	"github.com/samuel-adekunle/android-use/internal/lease"
	"github.com/samuel-adekunle/android-use/internal/ui"
)

// App holds shared runtime dependencies for MCP tool handlers.
type App struct {
	Runner     adb.Runner
	Cfg        config.Config
	RuntimeDir string
	Leases     *lease.Manager
	UICache    *ui.Cache
	NoShell    bool
}

func (a *App) resolve(ctx context.Context, device string) (adb.DeviceInfo, error) {
	d, err := adb.ResolveDevice(ctx, a.Runner, a.Cfg, device)
	if err != nil {
		return adb.DeviceInfo{}, err
	}
	_ = adb.EnsureRestored(ctx, a.Runner, a.RuntimeDir, d.PreferredTransport, d.CanonicalID)
	return d, nil
}

func (a *App) checkInteractiveScreen(ctx context.Context, transport string) error {
	st := adb.CheckScreenState(ctx, a.Runner, transport)
	if st.Locked {
		return errors.New("screen is locked (keyguard active); unlock the device before sending UI input")
	}
	if !st.Awake {
		return errors.New("screen is asleep; wake and unlock the device before sending UI input")
	}
	return nil
}

// BuildTools returns the MCP tool registry (14 tools, or 13 when NoShell is true).
func (a *App) BuildTools() []ToolDef {
	tools := []ToolDef{
		{
			Name:        "devices",
			Description: "List deduplicated Android devices (with active lease holders), or manage wireless pairing/connection (connect, disconnect, pair, wireless_arm, wireless_disarm).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"list", "connect", "disconnect", "pair", "wireless_arm", "wireless_disarm"},
						"description": "Defaults to list.",
					},
					"device": map[string]any{"type": "string", "description": "Device alias, canonical serial, or transport."},
					"target": map[string]any{"type": "string", "description": "alias, alias:port, or host:port for connect/disconnect/pair."},
					"code":   map[string]any{"type": "string", "description": "6-digit pairing code for pair."},
					"port":   map[string]any{"type": "integer", "description": "TCP port for wireless_arm (default 5555)."},
				},
				"additionalProperties": false,
			},
			Handler: a.handleDevices,
		},
		{
			Name:        "snapshot",
			Description: "Capture a pruned Android accessibility UI hierarchy with short element UIDs (e1, e2, ...), center coordinates, focus window, and snapshot_id.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device": map[string]any{"type": "string", "description": "Device alias or serial (optional when default/single device)."},
				},
				"additionalProperties": false,
			},
			Handler: a.handleSnapshot,
		},
		{
			Name:        "screenshot",
			Description: "Capture the current Android screen as an inline JPEG (default q80, max_width 720) or PNG, with dual FLAG_SECURE detection.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":    map[string]any{"type": "string"},
					"max_width": map[string]any{"type": "integer", "minimum": 120, "maximum": 2160, "description": "Maximum image width in pixels (default 720)."},
					"format":    map[string]any{"type": "string", "enum": []string{"jpeg", "png"}, "description": "Image format (default jpeg)."},
				},
				"additionalProperties": false,
			},
			Handler: a.handleScreenshot,
		},
		{
			Name:        "tap",
			Description: "Tap (or long-press) an element by snapshot uid or explicit pixel coordinates (x, y). Invalidates cached UI snapshot.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":      map[string]any{"type": "string"},
					"uid":         map[string]any{"type": "string", "description": "Element UID from latest snapshot (e.g. e12)."},
					"snapshot_id": map[string]any{"type": "string", "description": "Optional snapshot_id guard to prevent stale taps."},
					"x":           map[string]any{"type": "integer", "minimum": 0},
					"y":           map[string]any{"type": "integer", "minimum": 0},
					"long_press":  map[string]any{"type": "boolean"},
				},
				"additionalProperties": false,
			},
			Handler: a.handleTap,
		},
		{
			Name:        "type",
			Description: "Type text into the focused field (or tap uid first). Uses fast ASCII input text when safe, or ADBKeyboard (ADB_INPUT_B64) with crash-safe IME restore for UTF-8/symbols/multiline.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":      map[string]any{"type": "string"},
					"text":        map[string]any{"type": "string"},
					"uid":         map[string]any{"type": "string", "description": "Optional input element UID to tap before typing."},
					"snapshot_id": map[string]any{"type": "string"},
					"clear":       map[string]any{"type": "boolean", "description": "Select-all and delete existing text first."},
					"submit":      map[string]any{"type": "boolean", "description": "Press ENTER after typing."},
				},
				"required":             []string{"text"},
				"additionalProperties": false,
			},
			Handler: a.handleType,
		},
		{
			Name:        "swipe",
			Description: "Swipe by named direction (up, down, left, right) or explicit coordinates (x1, y1 -> x2, y2). Invalidates cached UI snapshot.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":      map[string]any{"type": "string"},
					"direction":   map[string]any{"type": "string", "enum": []string{"up", "down", "left", "right"}},
					"x1":          map[string]any{"type": "integer", "minimum": 0},
					"y1":          map[string]any{"type": "integer", "minimum": 0},
					"x2":          map[string]any{"type": "integer", "minimum": 0},
					"y2":          map[string]any{"type": "integer", "minimum": 0},
					"duration_ms": map[string]any{"type": "integer", "minimum": 50, "maximum": 5000},
				},
				"additionalProperties": false,
			},
			Handler: a.handleSwipe,
		},
		{
			Name:        "key",
			Description: "Send an Android keyevent (e.g. BACK, HOME, ENTER, RECENTS, WAKEUP, SLEEP, VOLUME_UP, or numeric code).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device": map[string]any{"type": "string"},
					"key":    map[string]any{"type": "string"},
				},
				"required":             []string{"key"},
				"additionalProperties": false,
			},
			Handler: a.handleKey,
		},
		{
			Name:        "launch",
			Description: "Launch an Android app by package name, explicit package+activity, or VIEW intent URI.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":   map[string]any{"type": "string"},
					"package":  map[string]any{"type": "string"},
					"activity": map[string]any{"type": "string"},
					"uri":      map[string]any{"type": "string"},
				},
				"additionalProperties": false,
			},
			Handler: a.handleLaunch,
		},
		{
			Name:        "packages",
			Description: "Inspect or manage installed Android packages (list, info, trim_caches, force_stop, clear_data, disable, enable, uninstall).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":  map[string]any{"type": "string"},
					"action":  map[string]any{"type": "string", "enum": []string{"list", "info", "trim_caches", "force_stop", "clear_data", "disable", "enable", "uninstall"}},
					"package": map[string]any{"type": "string"},
					"filter":  map[string]any{"type": "string", "enum": []string{"all", "user", "system", "disabled", "enabled"}},
				},
				"additionalProperties": false,
			},
			Handler: a.handlePackages,
		},
		{
			Name:        "notifications",
			Description: "List active notifications. Defaults to metadata-only (include_text=false) to avoid sweeping OTPs/chat previews into context.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":       map[string]any{"type": "string"},
					"include_text": map[string]any{"type": "boolean", "description": "Pass true to invoke --noredact and include title/text."},
					"package":      map[string]any{"type": "string", "description": "Optional package filter."},
				},
				"additionalProperties": false,
			},
			Handler: a.handleNotifications,
		},
		{
			Name:        "system_info",
			Description: "Return Android device model, OS version, battery, /data storage, IPs, and screen wake/lock state.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device": map[string]any{"type": "string"},
				},
				"additionalProperties": false,
			},
			Handler: a.handleSystemInfo,
		},
		{
			Name:        "settings",
			Description: "Read or update Android settings (system, secure, global).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":    map[string]any{"type": "string"},
					"action":    map[string]any{"type": "string", "enum": []string{"get", "put", "list"}},
					"namespace": map[string]any{"type": "string", "enum": []string{"system", "secure", "global"}},
					"key":       map[string]any{"type": "string"},
					"value":     map[string]any{"type": "string"},
				},
				"required":             []string{"namespace"},
				"additionalProperties": false,
			},
			Handler: a.handleSettings,
		},
		{
			Name:        "files",
			Description: "List, pull, or push files on the Android device (max 100 MiB for push).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":      map[string]any{"type": "string"},
					"action":      map[string]any{"type": "string", "enum": []string{"list", "pull", "push"}},
					"remote_path": map[string]any{"type": "string"},
					"local_path":  map[string]any{"type": "string"},
				},
				"required":             []string{"remote_path"},
				"additionalProperties": false,
			},
			Handler: a.handleFiles,
		},
	}

	if !a.NoShell {
		tools = append(tools, ToolDef{
			Name:        "shell",
			Description: "Execute a timeout-bounded adb shell command on the device (disabled when server runs with --no-shell).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"device":          map[string]any{"type": "string"},
					"command":         map[string]any{"type": "string"},
					"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 120},
				},
				"required":             []string{"command"},
				"additionalProperties": false,
			},
			Handler: a.handleShell,
		})
	}
	return tools
}

func (a *App) handleDevices(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Action string `json:"action"`
		Device string `json:"device"`
		Target string `json:"target"`
		Code   string `json:"code"`
		Port   int    `json:"port"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	act := strings.ToLower(strings.TrimSpace(in.Action))
	if act == "" {
		act = "list"
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()

	switch act {
	case "list":
		devices, err := adb.ListDevices(tctx, a.Runner, a.Cfg)
		if err != nil {
			return ToolResult{}, err
		}
		type enriched struct {
			adb.DeviceInfo
			LeaseHolder string `json:"lease_holder,omitempty"`
		}
		out := make([]enriched, 0, len(devices))
		for _, d := range devices {
			item := enriched{DeviceInfo: d}
			if a.Leases != nil {
				if st, err := a.Leases.Status(d.CanonicalID); err == nil && st.Active != nil {
					item.LeaseHolder = st.Active.PeerKey
				}
			}
			out = append(out, item)
		}
		return jsonResult(map[string]any{"devices": out, "default": a.Cfg.Default})
	case "connect":
		target := in.Target
		if target == "" {
			target = in.Device
		}
		msg, err := adb.Connect(tctx, a.Runner, a.Cfg, target)
		if err != nil {
			return ToolResult{}, err
		}
		return textResult(msg), nil
	case "disconnect":
		target := in.Target
		if target == "" {
			target = in.Device
		}
		msg, err := adb.Disconnect(tctx, a.Runner, a.Cfg, target)
		if err != nil {
			return ToolResult{}, err
		}
		return textResult(msg), nil
	case "pair":
		msg, err := adb.Pair(tctx, a.Runner, in.Target, in.Code)
		if err != nil {
			return ToolResult{}, err
		}
		return textResult(msg), nil
	case "wireless_arm":
		msg, err := adb.WirelessArm(tctx, a.Runner, a.Cfg, in.Device, in.Port)
		if err != nil {
			return ToolResult{}, err
		}
		return textResult(msg), nil
	case "wireless_disarm":
		msg, err := adb.WirelessDisarm(tctx, a.Runner, a.Cfg, in.Device)
		if err != nil {
			return ToolResult{}, err
		}
		return textResult(msg), nil
	default:
		return ToolResult{}, fmt.Errorf("unknown devices action %q", in.Action)
	}
}

func (a *App) handleSnapshot(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device string `json:"device"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	snap, err := ui.Dump(tctx, a.Runner, d.PreferredTransport, d.CanonicalID)
	if err != nil {
		return ToolResult{}, err
	}
	snap, err = a.UICache.Save(snap)
	if err != nil {
		return ToolResult{}, err
	}
	return jsonResult(snap)
}

func (a *App) handleScreenshot(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device   string `json:"device"`
		MaxWidth int    `json:"max_width"`
		Format   string `json:"format"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	res, err := adb.CaptureScreenshot(tctx, a.Runner, d.PreferredTransport, in.MaxWidth, in.Format)
	if err != nil {
		return ToolResult{}, err
	}
	meta, _ := json.Marshal(res)
	return ToolResult{
		Content: []ContentItem{
			{Type: "text", Text: string(meta)},
			{Type: "image", Data: base64.StdEncoding.EncodeToString(res.Data), MIMEType: res.MIMEType},
		},
	}, nil
}

func (a *App) handleTap(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device     string `json:"device"`
		UID        string `json:"uid"`
		SnapshotID string `json:"snapshot_id"`
		X          *int   `json:"x"`
		Y          *int   `json:"y"`
		LongPress  bool   `json:"long_press"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	if err := a.checkInteractiveScreen(tctx, d.PreferredTransport); err != nil {
		return ToolResult{}, err
	}
	var x, y int
	if in.UID != "" {
		el, err := a.UICache.ResolveElement(d.CanonicalID, in.UID, in.SnapshotID)
		if err != nil {
			return ToolResult{}, err
		}
		x, y = el.CX, el.CY
	} else if in.X != nil && in.Y != nil {
		x, y = *in.X, *in.Y
	} else {
		return ToolResult{}, errors.New("provide either uid or both x and y")
	}
	if err := adb.Tap(tctx, a.Runner, d.PreferredTransport, x, y, in.LongPress); err != nil {
		return ToolResult{}, err
	}
	a.UICache.Invalidate(d.CanonicalID)
	action := "tapped"
	if in.LongPress {
		action = "long-pressed"
	}
	return textResult(fmt.Sprintf("%s (%d, %d) on %s", action, x, y, d.CanonicalID)), nil
}

func (a *App) handleType(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device     string `json:"device"`
		Text       string `json:"text"`
		UID        string `json:"uid"`
		SnapshotID string `json:"snapshot_id"`
		Clear      bool   `json:"clear"`
		Submit     bool   `json:"submit"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	if err := a.checkInteractiveScreen(tctx, d.PreferredTransport); err != nil {
		return ToolResult{}, err
	}
	if in.UID != "" {
		el, err := a.UICache.ResolveElement(d.CanonicalID, in.UID, in.SnapshotID)
		if err != nil {
			return ToolResult{}, err
		}
		if err := adb.Tap(tctx, a.Runner, d.PreferredTransport, el.CX, el.CY, false); err != nil {
			return ToolResult{}, err
		}
		time.Sleep(150 * time.Millisecond)
	}
	method, err := adb.TypeText(tctx, a.Runner, a.RuntimeDir, d.PreferredTransport, d.CanonicalID, in.Text, in.Clear, in.Submit)
	if err != nil {
		return ToolResult{}, err
	}
	a.UICache.Invalidate(d.CanonicalID)
	return jsonResult(map[string]any{"ok": true, "canonical_id": d.CanonicalID, "method": method, "submitted": in.Submit})
}

func (a *App) handleSwipe(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device     string `json:"device"`
		Direction  string `json:"direction"`
		X1         int    `json:"x1"`
		Y1         int    `json:"y1"`
		X2         int    `json:"x2"`
		Y2         int    `json:"y2"`
		DurationMS int    `json:"duration_ms"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	if err := a.checkInteractiveScreen(tctx, d.PreferredTransport); err != nil {
		return ToolResult{}, err
	}
	if err := adb.Swipe(tctx, a.Runner, d.PreferredTransport, in.Direction, in.X1, in.Y1, in.X2, in.Y2, in.DurationMS); err != nil {
		return ToolResult{}, err
	}
	a.UICache.Invalidate(d.CanonicalID)
	return textResult(fmt.Sprintf("swiped on %s", d.CanonicalID)), nil
}

func (a *App) handleKey(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device string `json:"device"`
		Key    string `json:"key"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	if err := adb.Key(tctx, a.Runner, d.PreferredTransport, in.Key); err != nil {
		return ToolResult{}, err
	}
	a.UICache.Invalidate(d.CanonicalID)
	return textResult(fmt.Sprintf("sent key %s to %s", in.Key, d.CanonicalID)), nil
}

func (a *App) handleLaunch(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device   string `json:"device"`
		Package  string `json:"package"`
		Activity string `json:"activity"`
		URI      string `json:"uri"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	out, err := adb.Launch(tctx, a.Runner, d.PreferredTransport, in.Package, in.Activity, in.URI)
	if err != nil {
		return ToolResult{}, err
	}
	a.UICache.Invalidate(d.CanonicalID)
	if out == "" {
		out = "launched"
	}
	return textResult(out), nil
}

func (a *App) handlePackages(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device  string `json:"device"`
		Action  string `json:"action"`
		Package string `json:"package"`
		Filter  string `json:"filter"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	out, err := adb.Packages(tctx, a.Runner, d.PreferredTransport, in.Action, in.Package, in.Filter)
	if err != nil {
		return ToolResult{}, err
	}
	return textResult(out), nil
}

func (a *App) handleNotifications(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device      string `json:"device"`
		IncludeText bool   `json:"include_text"`
		Package     string `json:"package"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	items, err := adb.Notifications(tctx, a.Runner, d.PreferredTransport, in.IncludeText, in.Package)
	if err != nil {
		return ToolResult{}, err
	}
	return jsonResult(map[string]any{"count": len(items), "include_text": in.IncludeText, "notifications": items})
}

func (a *App) handleSystemInfo(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device string `json:"device"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	rep, err := adb.SystemInfo(tctx, a.Runner, d.PreferredTransport)
	if err != nil {
		return ToolResult{}, err
	}
	return jsonResult(rep)
}

func (a *App) handleSettings(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device    string `json:"device"`
		Action    string `json:"action"`
		Namespace string `json:"namespace"`
		Key       string `json:"key"`
		Value     string `json:"value"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	out, err := adb.Settings(tctx, a.Runner, d.PreferredTransport, in.Action, in.Namespace, in.Key, in.Value)
	if err != nil {
		return ToolResult{}, err
	}
	return textResult(out), nil
}

func (a *App) handleFiles(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device     string `json:"device"`
		Action     string `json:"action"`
		RemotePath string `json:"remote_path"`
		LocalPath  string `json:"local_path"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	out, err := adb.Files(tctx, a.Runner, d.PreferredTransport, in.Action, in.RemotePath, in.LocalPath)
	if err != nil {
		return ToolResult{}, err
	}
	return textResult(out), nil
}

func (a *App) handleShell(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var in struct {
		Device         string `json:"device"`
		Command        string `json:"command"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 125*time.Second)
	defer cancel()
	d, err := a.resolve(tctx, in.Device)
	if err != nil {
		return ToolResult{}, err
	}
	out, err := adb.Shell(tctx, a.Runner, d.PreferredTransport, in.Command, in.TimeoutSeconds)
	if err != nil {
		return ToolResult{
			Content: []ContentItem{{Type: "text", Text: strings.TrimSpace(out + "\n" + err.Error())}},
			IsError: true,
		}, nil
	}
	return textResult(out), nil
}
