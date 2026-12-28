package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/samuel-adekunle/android-use/internal/config"
	"github.com/samuel-adekunle/android-use/internal/lease"
	"github.com/samuel-adekunle/android-use/internal/ui"
)

type mockRunner struct {
	pngData []byte
}

func (m *mockRunner) Run(_ context.Context, args ...string) ([]byte, []byte, error) {
	if len(args) >= 2 && args[0] == "devices" {
		return []byte("List of devices attached\nSER123 device model:Pixel transport_id:1\n"), nil, nil
	}
	return nil, nil, nil
}

func (m *mockRunner) RunRaw(_ context.Context, _ int64, _ ...string) ([]byte, error) {
	return m.pngData, nil
}

func samplePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return b.Bytes()
}

func TestMCPInitializeListAndScreenshot(t *testing.T) {
	dir := t.TempDir()
	app := &App{
		Runner:     &mockRunner{pngData: samplePNG(t)},
		Cfg:        config.DefaultConfig(),
		RuntimeDir: dir,
		Leases:     lease.NewManager(dir, config.DefaultConfig().Lease),
		UICache:    ui.NewCache(dir, ui.DefaultCacheTTL),
		NoShell:    false,
	}
	srv := NewServer("android-use", "0.1.0", app.BuildTools())

	initResp := srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	if initResp == nil || initResp.Error != nil {
		t.Fatalf("initialize failed: %+v", initResp)
	}

	// Notification produces nil response.
	if resp := srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); resp != nil {
		t.Fatalf("expected nil response for notification, got %+v", resp)
	}

	listResp := srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	listBytes, _ := json.Marshal(listResp.Result)
	if !strings.Contains(string(listBytes), `"name":"shell"`) {
		t.Fatalf("expected shell tool when NoShell=false: %s", listBytes)
	}
	if len(app.BuildTools()) != 14 {
		t.Fatalf("expected 14 tools, got %d", len(app.BuildTools()))
	}

	shotResp := srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"screenshot","arguments":{"format":"jpeg"}}}`))
	tr, ok := shotResp.Result.(ToolResult)
	if !ok || tr.IsError || len(tr.Content) != 2 || tr.Content[1].Type != "image" || tr.Content[1].MIMEType != "image/jpeg" {
		t.Fatalf("unexpected screenshot tool result: %+v", shotResp.Result)
	}

	// Verify --no-shell omits shell tool.
	app.NoShell = true
	if len(app.BuildTools()) != 13 {
		t.Fatalf("expected 13 tools when NoShell=true, got %d", len(app.BuildTools()))
	}
}
