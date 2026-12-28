package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/samuel-adekunle/android-use/internal/adb"
	"github.com/samuel-adekunle/android-use/internal/config"
	"github.com/samuel-adekunle/android-use/internal/lease"
	"github.com/samuel-adekunle/android-use/internal/mcp"
	"github.com/samuel-adekunle/android-use/internal/ui"
)

const version = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage(os.Stdout)
		return 0
	}
	cmd := args[0]
	rest := args[1:]

	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		printUsage(os.Stdout)
		return 0
	}
	if cmd == "version" || cmd == "--version" {
		fmt.Printf("android-use %s\n", version)
		return 0
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "android-use: %v\n", err)
		return 1
	}
	runtimeDir := config.RuntimeDir()
	runner := adb.NewExecRunner()
	leases := lease.NewManager(runtimeDir, cfg.Lease)
	uiCache := ui.NewCache(runtimeDir, ui.DefaultCacheTTL)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "mcp-server", "mcp":
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		noShell := fs.Bool("no-shell", false, "Disable the raw shell MCP tool")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		app := &mcp.App{
			Runner:     runner,
			Cfg:        cfg,
			RuntimeDir: runtimeDir,
			Leases:     leases,
			UICache:    uiCache,
			NoShell:    *noShell,
		}
		srv := mcp.NewServer("android-use", version, app.BuildTools())
		if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "android-use mcp-server: %v\n", err)
			return 1
		}
		return 0

	case "hook":
		return runHook(ctx, rest, cfg, runner, runtimeDir, leases)

	case "lease":
		return runLease(ctx, rest, cfg, runner, runtimeDir, leases)

	case "devices":
		fs := flag.NewFlagSet("devices", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		devs, err := adb.ListDevices(tctx, runner, cfg)
		if err != nil {
			return die(err)
		}
		if *asJSON {
			return printJSON(devs)
		}
		if len(devs) == 0 {
			fmt.Println("No Android devices attached.")
			return 0
		}
		for _, d := range devs {
			alias := d.Alias
			if alias == "" {
				alias = "-"
			}
			holder := ""
			if st, err := leases.Status(d.CanonicalID); err == nil && st.Active != nil {
				holder = " lease=" + st.Active.PeerKey
			}
			fmt.Printf("%s\talias=%s\tstate=%s\ttransport=%s (%s)\tmodel=%s%s\n",
				d.CanonicalID, alias, d.State, d.PreferredTransport, d.PreferredKind, d.Model, holder)
		}
		return 0

	case "pair":
		if len(rest) < 2 {
			return die(errors.New("usage: android-use pair <host:port> <code>"))
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := adb.Pair(tctx, runner, rest[0], rest[1])
		if err != nil {
			return die(err)
		}
		fmt.Println(out)
		return 0

	case "connect":
		target := ""
		if len(rest) > 0 {
			target = rest[0]
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		out, err := adb.Connect(tctx, runner, cfg, target)
		if err != nil {
			return die(err)
		}
		fmt.Println(out)
		return 0

	case "disconnect":
		target := ""
		if len(rest) > 0 {
			target = rest[0]
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		out, err := adb.Disconnect(tctx, runner, cfg, target)
		if err != nil {
			return die(err)
		}
		fmt.Println(out)
		return 0

	case "wireless":
		if len(rest) == 0 {
			return die(errors.New("usage: android-use wireless {arm|disarm} [--device <alias>] [--port 5555]"))
		}
		sub := rest[0]
		fs := flag.NewFlagSet("wireless "+sub, flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		port := fs.Int("port", config.DefaultTCPPort, "TCP port for arm")
		if err := fs.Parse(rest[1:]); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var out string
		var err error
		switch sub {
		case "arm":
			out, err = adb.WirelessArm(tctx, runner, cfg, *dev, *port)
		case "disarm":
			out, err = adb.WirelessDisarm(tctx, runner, cfg, *dev)
		default:
			err = fmt.Errorf("unknown wireless subcommand %q (expected arm or disarm)", sub)
		}
		if err != nil {
			return die(err)
		}
		fmt.Println(out)
		return 0

	case "snapshot":
		fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		snap, err := ui.Dump(tctx, runner, d.PreferredTransport, d.CanonicalID)
		if err != nil {
			return die(err)
		}
		snap, err = uiCache.Save(snap)
		if err != nil {
			return die(err)
		}
		return printJSON(snap)

	case "screenshot":
		fs := flag.NewFlagSet("screenshot", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		outPath := fs.String("out", "screenshot.jpg", "Output image path")
		maxWidth := fs.Int("max-width", 720, "Maximum width in pixels")
		format := fs.String("format", "jpeg", "Image format (jpeg or png)")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		res, err := adb.CaptureScreenshot(tctx, runner, d.PreferredTransport, *maxWidth, *format)
		if err != nil {
			return die(err)
		}
		if err := os.WriteFile(*outPath, res.Data, 0o600); err != nil {
			return die(err)
		}
		return printJSON(map[string]any{
			"path":                  *outPath,
			"mime_type":             res.MIMEType,
			"width":                 res.Width,
			"height":                res.Height,
			"flag_secure_suspected": res.FlagSecureSuspected,
			"flag_secure_reason":    res.FlagSecureReason,
		})

	case "tap":
		fs := flag.NewFlagSet("tap", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		uid := fs.String("uid", "", "Element UID from latest snapshot")
		snapID := fs.String("snapshot-id", "", "Snapshot ID guard")
		longPress := fs.Bool("long-press", false, "Long press")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		var x, y int
		if *uid != "" {
			el, err := uiCache.ResolveElement(d.CanonicalID, *uid, *snapID)
			if err != nil {
				return die(err)
			}
			x, y = el.CX, el.CY
		} else if fs.NArg() == 1 && strings.HasPrefix(fs.Arg(0), "e") {
			el, err := uiCache.ResolveElement(d.CanonicalID, fs.Arg(0), *snapID)
			if err != nil {
				return die(err)
			}
			x, y = el.CX, el.CY
		} else if fs.NArg() == 2 {
			x, err = strconv.Atoi(fs.Arg(0))
			if err != nil {
				return die(err)
			}
			y, err = strconv.Atoi(fs.Arg(1))
			if err != nil {
				return die(err)
			}
		} else {
			return die(errors.New("usage: android-use tap [--device d] (--uid e12 | e12 | <x> <y>)"))
		}
		if err := adb.Tap(tctx, runner, d.PreferredTransport, x, y, *longPress); err != nil {
			return die(err)
		}
		uiCache.Invalidate(d.CanonicalID)
		fmt.Printf("tapped (%d, %d) on %s\n", x, y, d.CanonicalID)
		return 0

	case "type":
		fs := flag.NewFlagSet("type", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		uid := fs.String("uid", "", "Element UID to focus first")
		clear := fs.Bool("clear", false, "Clear focused field first")
		submit := fs.Bool("submit", false, "Press ENTER after typing")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		text := strings.Join(fs.Args(), " ")
		if text == "" && !*clear && !*submit {
			return die(errors.New("usage: android-use type [--device d] [--uid e1] [--clear] [--submit] <text>"))
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		_ = adb.EnsureRestored(tctx, runner, runtimeDir, d.PreferredTransport, d.CanonicalID)
		if *uid != "" {
			el, err := uiCache.ResolveElement(d.CanonicalID, *uid, "")
			if err != nil {
				return die(err)
			}
			if err := adb.Tap(tctx, runner, d.PreferredTransport, el.CX, el.CY, false); err != nil {
				return die(err)
			}
			time.Sleep(150 * time.Millisecond)
		}
		method, err := adb.TypeText(tctx, runner, runtimeDir, d.PreferredTransport, d.CanonicalID, text, *clear, *submit)
		if err != nil {
			return die(err)
		}
		uiCache.Invalidate(d.CanonicalID)
		fmt.Printf("typed via %s on %s\n", method, d.CanonicalID)
		return 0

	case "swipe":
		fs := flag.NewFlagSet("swipe", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		dir := fs.String("direction", "", "up, down, left, or right")
		dur := fs.Int("duration-ms", 300, "Swipe duration in ms")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		var x1, y1, x2, y2 int
		if *dir == "" {
			if fs.NArg() == 1 {
				*dir = fs.Arg(0)
			} else if fs.NArg() == 4 {
				x1, _ = strconv.Atoi(fs.Arg(0))
				y1, _ = strconv.Atoi(fs.Arg(1))
				x2, _ = strconv.Atoi(fs.Arg(2))
				y2, _ = strconv.Atoi(fs.Arg(3))
			} else {
				return die(errors.New("usage: android-use swipe [--device d] (<up|down|left|right> | <x1> <y1> <x2> <y2>)"))
			}
		}
		if err := adb.Swipe(tctx, runner, d.PreferredTransport, *dir, x1, y1, x2, y2, *dur); err != nil {
			return die(err)
		}
		uiCache.Invalidate(d.CanonicalID)
		fmt.Printf("swiped on %s\n", d.CanonicalID)
		return 0

	case "key":
		fs := flag.NewFlagSet("key", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() < 1 {
			return die(errors.New("usage: android-use key [--device d] <KEYCODE|NAME>"))
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		if err := adb.Key(tctx, runner, d.PreferredTransport, fs.Arg(0)); err != nil {
			return die(err)
		}
		uiCache.Invalidate(d.CanonicalID)
		fmt.Printf("sent key %s\n", fs.Arg(0))
		return 0

	case "launch":
		fs := flag.NewFlagSet("launch", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		pkg := fs.String("package", "", "Package name")
		act := fs.String("activity", "", "Activity name")
		uri := fs.String("uri", "", "VIEW intent URI")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if *pkg == "" && *uri == "" && fs.NArg() == 1 {
			arg := fs.Arg(0)
			if strings.Contains(arg, "://") {
				*uri = arg
			} else {
				*pkg = arg
			}
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		out, err := adb.Launch(tctx, runner, d.PreferredTransport, *pkg, *act, *uri)
		if err != nil {
			return die(err)
		}
		uiCache.Invalidate(d.CanonicalID)
		fmt.Println(out)
		return 0

	case "packages":
		fs := flag.NewFlagSet("packages", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		action := fs.String("action", "list", "list|info|trim_caches|force_stop|clear_data|disable|enable|uninstall")
		pkg := fs.String("package", "", "Target package")
		filter := fs.String("filter", "all", "all|user|system|disabled|enabled")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		out, err := adb.Packages(tctx, runner, d.PreferredTransport, *action, *pkg, *filter)
		if err != nil {
			return die(err)
		}
		fmt.Println(out)
		return 0

	case "notifications":
		fs := flag.NewFlagSet("notifications", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		includeText := fs.Bool("include-text", false, "Include title and body via --noredact")
		pkg := fs.String("package", "", "Package filter")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		items, err := adb.Notifications(tctx, runner, d.PreferredTransport, *includeText, *pkg)
		if err != nil {
			return die(err)
		}
		return printJSON(map[string]any{"count": len(items), "include_text": *includeText, "notifications": items})

	case "system-info":
		fs := flag.NewFlagSet("system-info", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		rep, err := adb.SystemInfo(tctx, runner, d.PreferredTransport)
		if err != nil {
			return die(err)
		}
		return printJSON(rep)

	case "settings":
		fs := flag.NewFlagSet("settings", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		action := fs.String("action", "get", "get|put|list")
		ns := fs.String("namespace", "global", "system|secure|global")
		key := fs.String("key", "", "Setting key")
		val := fs.String("value", "", "Setting value")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, adb.DefaultTimeout)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		out, err := adb.Settings(tctx, runner, d.PreferredTransport, *action, *ns, *key, *val)
		if err != nil {
			return die(err)
		}
		fmt.Println(out)
		return 0

	case "files":
		fs := flag.NewFlagSet("files", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		action := fs.String("action", "list", "list|pull|push")
		remote := fs.String("remote", "", "Remote path")
		local := fs.String("local", "", "Local path")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		tctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		out, err := adb.Files(tctx, runner, d.PreferredTransport, *action, *remote, *local)
		if err != nil {
			return die(err)
		}
		fmt.Println(out)
		return 0

	case "shell":
		fs := flag.NewFlagSet("shell", flag.ContinueOnError)
		dev := fs.String("device", "", "Device alias or serial")
		timeout := fs.Int("timeout", 15, "Timeout seconds")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		cmdStr := strings.Join(fs.Args(), " ")
		tctx, cancel := context.WithTimeout(ctx, 125*time.Second)
		defer cancel()
		d, err := adb.ResolveDevice(tctx, runner, cfg, *dev)
		if err != nil {
			return die(err)
		}
		out, err := adb.Shell(tctx, runner, d.PreferredTransport, cmdStr, *timeout)
		if out != "" {
			fmt.Println(out)
		}
		if err != nil {
			return die(err)
		}
		return 0

	default:
		fmt.Fprintf(os.Stderr, "Unknown command %q\n\n", cmd)
		printUsage(os.Stderr)
		return 2
	}
}

type agyHookInput struct {
	ConversationID string `json:"conversationId"`
	ToolCall       struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
	FullyIdle bool `json:"fullyIdle"`
}

func runHook(ctx context.Context, args []string, cfg config.Config, runner adb.Runner, runtimeDir string, leases *lease.Manager) int {
	if len(args) == 0 {
		fmt.Print("{}")
		return 0
	}
	mode := args[0]
	fs := flag.NewFlagSet("hook "+mode, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agentFlag := fs.String("agent", "", "Override agent (agy or opencode)")
	sessionFlag := fs.String("session", "", "Override session ID")
	rootSessionFlag := fs.String("root-session", "", "Override root session ID")
	toolFlag := fs.String("tool", "", "Override tool name")
	deviceFlag := fs.String("device", "", "Override device selector")
	_ = fs.Parse(args[1:])

	var payload agyHookInput
	if *sessionFlag == "" {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4*1024*1024))
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			_ = json.Unmarshal(raw, &payload)
		}
	}

	agent := *agentFlag
	if agent == "" {
		if payload.ConversationID != "" {
			agent = "agy"
		} else {
			agent = "cli"
		}
	}
	sessionID := *sessionFlag
	if sessionID == "" {
		sessionID = payload.ConversationID
	}
	rootSessionID := *rootSessionFlag
	if rootSessionID == "" {
		rootSessionID = sessionID
	}
	toolName := *toolFlag
	if toolName == "" {
		toolName = payload.ToolCall.Name
	}
	deviceSel := *deviceFlag
	if deviceSel == "" && payload.ToolCall.Args != nil {
		if v, ok := payload.ToolCall.Args["device"].(string); ok {
			deviceSel = v
		}
	}
	action := ""
	if payload.ToolCall.Args != nil {
		if v, ok := payload.ToolCall.Args["action"].(string); ok {
			action = strings.ToLower(strings.TrimSpace(v))
		}
	}

	caller := lease.Caller{
		Agent:         agent,
		SessionID:     sessionID,
		RootSessionID: rootSessionID,
		PeerKey:       agent + ":" + rootSessionID,
	}

	switch mode {
	case "pre":
		// Read-only devices listing never acquires a device lease.
		if (strings.HasSuffix(toolName, "_devices") || toolName == "devices" || strings.HasSuffix(toolName, ".devices")) && (action == "" || action == "list") {
			fmt.Print(`{"decision":"allow"}`)
			return 0
		}
		if sessionID == "" {
			fmt.Print(`{"decision":"allow"}`)
			return 0
		}
		canonicalID := adb.CanonicalHint(cfg, deviceSel)
		dec, err := leases.AcquireOrRenew(canonicalID, caller, toolName, -1)
		if err != nil {
			// Hooks fail open on internal errors.
			fmt.Print(`{"decision":"allow"}`)
			return 0
		}
		if dec.Allowed {
			fmt.Print(`{"decision":"allow"}`)
			return 0
		}
		out, _ := json.Marshal(map[string]any{
			"decision": "deny",
			"reason":   dec.Reason,
		})
		fmt.Print(string(out))
		return 0

	case "renew":
		if sessionID == "" {
			fmt.Print("{}")
			return 0
		}
		canonicalID := adb.CanonicalHint(cfg, deviceSel)
		_ = leases.Renew(canonicalID, caller, toolName)
		fmt.Print("{}")
		return 0

	case "stop":
		if sessionID == "" {
			fmt.Print("{}")
			return 0
		}
		peerKey := ""
		if agent != "" && rootSessionID != "" {
			peerKey = agent + ":" + rootSessionID
		}
		released, _ := leases.ReleaseBySession(sessionID, peerKey)
		// Best-effort restore of any persisted dirty IME/stayon on released devices.
		if len(released) > 0 {
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			for _, id := range released {
				if d, err := adb.ResolveDevice(rctx, runner, cfg, id); err == nil {
					_ = adb.EnsureRestored(rctx, runner, runtimeDir, d.PreferredTransport, d.CanonicalID)
				}
			}
		}
		fmt.Print("{}")
		return 0

	default:
		fmt.Print("{}")
		return 0
	}
}

func runLease(ctx context.Context, args []string, cfg config.Config, runner adb.Runner, runtimeDir string, leases *lease.Manager) int {
	if len(args) == 0 {
		return die(errors.New("usage: android-use lease {status|enqueue|yield|release|handoff} [flags]"))
	}
	sub := args[0]
	fs := flag.NewFlagSet("lease "+sub, flag.ContinueOnError)
	dev := fs.String("device", "", "Device alias or canonical ID")
	peer := fs.String("peer", "", "Caller peer key (<agent:id>)")
	session := fs.String("session", "", "Caller session ID")
	note := fs.String("note", "", "Optional waiter note")
	grace := fs.Int("grace", cfg.Lease.GraceSeconds, "Reservation grace seconds for handoff")
	force := fs.Bool("force", false, "Force release or handoff")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	buildCaller := func() lease.Caller {
		c := lease.Caller{
			Agent:     "cli",
			SessionID: *session,
			PeerKey:   *peer,
			Note:      *note,
		}
		if *peer != "" {
			if a, rest, ok := strings.Cut(*peer, ":"); ok {
				c.Agent = a
				if c.RootSessionID == "" {
					c.RootSessionID = rest
				}
				if c.SessionID == "" {
					c.SessionID = rest
				}
			}
		}
		return c.Normalize()
	}

	switch sub {
	case "status":
		if *dev != "" {
			id := adb.CanonicalHint(cfg, *dev)
			st, err := leases.Status(id)
			if err != nil {
				return die(err)
			}
			return printJSON(st)
		}
		all, err := leases.ListStates()
		if err != nil {
			return die(err)
		}
		return printJSON(map[string]any{"lease_dir": leases.Dir, "devices": all})

	case "enqueue":
		id := adb.CanonicalHint(cfg, *dev)
		pos, st, err := leases.Enqueue(id, buildCaller())
		if err != nil {
			return die(err)
		}
		return printJSON(map[string]any{"ok": true, "canonical_id": id, "position": pos, "state": st})

	case "yield":
		id := adb.CanonicalHint(cfg, *dev)
		res, err := leases.Yield(id, buildCaller())
		if err != nil {
			return die(err)
		}
		return printJSON(res)

	case "release":
		id := adb.CanonicalHint(cfg, *dev)
		res, err := leases.Release(id, buildCaller(), *force)
		if err != nil {
			return die(err)
		}
		if res.Released {
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if d, err := adb.ResolveDevice(rctx, runner, cfg, id); err == nil {
				_ = adb.EnsureRestored(rctx, runner, runtimeDir, d.PreferredTransport, d.CanonicalID)
			}
		}
		return printJSON(res)

	case "handoff":
		if fs.NArg() < 1 {
			return die(errors.New("usage: android-use lease handoff <agent:id> [--device d] [--peer <from>] [--grace sec] [--force]"))
		}
		target := fs.Arg(0)
		id := adb.CanonicalHint(cfg, *dev)
		res, err := leases.Handoff(id, buildCaller(), target, *grace, *force)
		if err != nil {
			return die(err)
		}
		return printJSON(map[string]any{"ok": true, "canonical_id": id, "reservation": res})

	default:
		return die(fmt.Errorf("unknown lease subcommand %q", sub))
	}
}

func printJSON(v any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return die(err)
	}
	return 0
}

func die(err error) int {
	fmt.Fprintf(os.Stderr, "android-use: %v\n", err)
	return 1
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: android-use <command> [flags]

Commands:
  mcp-server [--no-shell]            Run stdio JSON-RPC 2.0 MCP server
  hook {pre|renew|stop}              Lifecycle hook handler for Antigravity / OpenCode
  lease {status|enqueue|yield|release|handoff}
                                     Inspect or coordinate per-device leases
  devices [--json]                   List deduplicated Android devices
  pair <host:port> <code>            Pair Android 11+ Wireless Debugging
  connect [alias|alias:port|h:p]     Connect over TCP/TLS ADB
  disconnect [target]                Disconnect TCP/TLS transport
  wireless {arm|disarm}              Enable/disable TCP port 5555 (opt-in)
  snapshot [--device d]              Capture pruned UI XML tree with UIDs
  screenshot [--device d] [--out f]  Capture JPEG/PNG screenshot with FLAG_SECURE check
  tap [--device d] <uid|x y>         Tap element UID or coordinates
  type [--device d] <text>           Type via ASCII fast path or ADBKeyboard
  swipe [--device d] <dir|x1 y1 x2 y2>
  key [--device d] <NAME|CODE>
  launch [--device d] <pkg|uri>
  packages [--action ...] [--package p] [--filter f]
  notifications [--include-text] [--package p]
  system-info [--device d]
  settings --namespace <ns> [--action get|put|list] [--key k] [--value v]
  files --remote <path> [--action list|pull|push] [--local <path>]
  shell [--device d] <command>
  version`)
}
