package adb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
)

var pngMagic = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// ScreenshotResult contains encoded screenshot bytes plus capture metadata.
type ScreenshotResult struct {
	Data                []byte `json:"-"`
	MIMEType            string `json:"mime_type"`
	Width               int    `json:"width"`
	Height              int    `json:"height"`
	OriginalWidth       int    `json:"original_width"`
	OriginalHeight      int    `json:"original_height"`
	FlagSecureSuspected bool   `json:"flag_secure_suspected"`
	FlagSecureReason    string `json:"flag_secure_reason,omitempty"`
}

// CaptureScreenshot grabs a PNG via exec-out, checks FLAG_SECURE, downscales with area-average/bilinear filtering, and encodes as JPEG or PNG.
func CaptureScreenshot(ctx context.Context, runner Runner, transport string, maxWidth int, format string) (ScreenshotResult, error) {
	if maxWidth <= 0 {
		maxWidth = 720
	}
	fmtName := strings.ToLower(strings.TrimSpace(format))
	if fmtName == "" {
		fmtName = "jpeg"
	}
	if fmtName != "jpeg" && fmtName != "jpg" && fmtName != "png" {
		return ScreenshotResult{}, fmt.Errorf("unsupported screenshot format %q (expected jpeg or png)", format)
	}

	windowFlagSecure := detectFocusedFlagSecure(ctx, runner, transport)

	raw, err := ShellExecRaw(ctx, runner, transport, MaxScreenshotSize, "sh", "-c", "screencap -p 2>/dev/null")
	if err != nil {
		if windowFlagSecure {
			return ScreenshotResult{}, fmt.Errorf("screencap failed on FLAG_SECURE window: %w", err)
		}
		return ScreenshotResult{}, err
	}
	if len(raw) == 0 {
		if windowFlagSecure {
			return ScreenshotResult{}, errors.New("screencap returned 0 bytes (focused window has FLAG_SECURE)")
		}
		return ScreenshotResult{}, errors.New("screencap returned 0 bytes (FLAG_SECURE or display capture blocked)")
	}
	if !bytes.HasPrefix(raw, pngMagic) {
		return ScreenshotResult{}, errors.New("screencap did not return a valid PNG stream")
	}

	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return ScreenshotResult{}, fmt.Errorf("decode screencap PNG: %w", err)
	}
	bounds := img.Bounds()
	origW, origH := bounds.Dx(), bounds.Dy()

	interiorBlack := isInteriorMostlyBlack(img)
	flagSecure := windowFlagSecure || interiorBlack
	reason := ""
	switch {
	case windowFlagSecure && interiorBlack:
		reason = "focused window reports FLAG_SECURE and viewport interior is black"
	case windowFlagSecure:
		reason = "focused window reports FLAG_SECURE"
	case interiorBlack:
		reason = "viewport interior (excluding status/navigation bars) is uniformly black"
	}

	scaled := img
	if origW > maxWidth {
		targetH := int(math.Round(float64(origH) * float64(maxWidth) / float64(origW)))
		if targetH < 1 {
			targetH = 1
		}
		scaled = DownscaleAreaAverage(img, maxWidth, targetH)
	}
	sb := scaled.Bounds()

	var buf bytes.Buffer
	var mimeType string
	if fmtName == "png" {
		if err := png.Encode(&buf, scaled); err != nil {
			return ScreenshotResult{}, fmt.Errorf("encode PNG: %w", err)
		}
		mimeType = "image/png"
	} else {
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: 80}); err != nil {
			return ScreenshotResult{}, fmt.Errorf("encode JPEG: %w", err)
		}
		mimeType = "image/jpeg"
	}

	return ScreenshotResult{
		Data:                buf.Bytes(),
		MIMEType:            mimeType,
		Width:               sb.Dx(),
		Height:              sb.Dy(),
		OriginalWidth:       origW,
		OriginalHeight:      origH,
		FlagSecureSuspected: flagSecure,
		FlagSecureReason:    reason,
	}, nil
}

func detectFocusedFlagSecure(ctx context.Context, runner Runner, transport string) bool {
	out, _, err := ShellExec(ctx, runner, transport, "sh", "-c", "dumpsys window windows | grep -E 'mCurrentFocus|Window\\{|fl=' | head -n 80")
	if err != nil {
		return false
	}
	focusName := ""
	lines := strings.Split(out, "\n")
	for _, line := range lines {
		if strings.Contains(line, "mCurrentFocus=") {
			if idx := strings.Index(line, " "); idx >= 0 {
				focusName = strings.TrimSpace(strings.TrimSuffix(line[strings.LastIndex(line, " ")+1:], "}"))
			}
		}
	}
	inFocused := focusName == ""
	for _, line := range lines {
		if focusName != "" && strings.Contains(line, "Window{") {
			inFocused = strings.Contains(line, focusName)
		}
		if inFocused && (strings.Contains(line, "FLAG_SECURE") || strings.Contains(line, "0x00002000")) {
			return true
		}
	}
	return false
}

// isInteriorMostlyBlack samples the middle viewport (excluding top 8% status bar and bottom 6% nav bar).
func isInteriorMostlyBlack(img image.Image) bool {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 10 || h < 10 {
		return false
	}
	yStart := b.Min.Y + int(float64(h)*0.08)
	yEnd := b.Min.Y + int(float64(h)*0.94)
	xStart := b.Min.X + int(float64(w)*0.05)
	xEnd := b.Min.X + int(float64(w)*0.95)
	if yEnd <= yStart || xEnd <= xStart {
		return false
	}
	stepX := (xEnd - xStart) / 24
	if stepX < 1 {
		stepX = 1
	}
	stepY := (yEnd - yStart) / 32
	if stepY < 1 {
		stepY = 1
	}
	total, black := 0, 0
	for y := yStart; y < yEnd; y += stepY {
		for x := xStart; x < xEnd; x += stepX {
			r, g, bl, _ := img.At(x, y).RGBA()
			// RGBA returns 16-bit values 0..65535; <= 512 (~2/255) is near-pure black.
			if r <= 512 && g <= 512 && bl <= 512 {
				black++
			}
			total++
		}
	}
	return total > 0 && float64(black)/float64(total) >= 0.995
}

// DownscaleAreaAverage performs pure-Go box/area-average downscaling for crisp UI text.
func DownscaleAreaAverage(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}
	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)
	for dy := 0; dy < dstH; dy++ {
		sy0 := int(math.Floor(float64(dy) * scaleY))
		sy1 := int(math.Ceil(float64(dy+1) * scaleY))
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > srcH {
			sy1 = srcH
		}
		for dx := 0; dx < dstW; dx++ {
			sx0 := int(math.Floor(float64(dx) * scaleX))
			sx1 := int(math.Ceil(float64(dx+1) * scaleX))
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > srcW {
				sx1 = srcW
			}
			var sumR, sumG, sumB, sumA uint64
			var count uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					r, g, b, a := src.At(sb.Min.X+sx, sb.Min.Y+sy).RGBA()
					sumR += uint64(r)
					sumG += uint64(g)
					sumB += uint64(b)
					sumA += uint64(a)
					count++
				}
			}
			if count == 0 {
				continue
			}
			dst.SetRGBA(dx, dy, color.RGBA{
				R: uint8((sumR / count) >> 8),
				G: uint8((sumG / count) >> 8),
				B: uint8((sumB / count) >> 8),
				A: uint8((sumA / count) >> 8),
			})
		}
	}
	return dst
}
