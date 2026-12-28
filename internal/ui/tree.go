package ui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/samuel-adekunle/android-use/internal/adb"
)

var boundsRe = regexp.MustCompile(`\[(\d+),(\d+)\]\[(\d+),(\d+)\]`)

// Element represents a pruned, addressable UI node in an Android accessibility dump.
type Element struct {
	UID         string `json:"uid"`
	Class       string `json:"class,omitempty"`
	Text        string `json:"text,omitempty"`
	ContentDesc string `json:"content_desc,omitempty"`
	ResourceID  string `json:"resource_id,omitempty"`
	Package     string `json:"package,omitempty"`
	Bounds      string `json:"bounds"`
	CX          int    `json:"cx"`
	CY          int    `json:"cy"`
	Clickable   bool   `json:"clickable,omitempty"`
	Editable    bool   `json:"editable,omitempty"`
	Scrollable  bool   `json:"scrollable,omitempty"`
	Checkable   bool   `json:"checkable,omitempty"`
	Checked     bool   `json:"checked,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// Snapshot holds a parsed UI hierarchy dump tied to a monotonic snapshot ID.
type Snapshot struct {
	SnapshotID  string    `json:"snapshot_id"`
	CanonicalID string    `json:"canonical_id"`
	Focus       string    `json:"focus,omitempty"`
	CapturedAt  int64     `json:"captured_at"`
	Elements    []Element `json:"elements"`
}

type xmlNode struct {
	Text        string    `xml:"text,attr"`
	ResourceID  string    `xml:"resource-id,attr"`
	Class       string    `xml:"class,attr"`
	Package     string    `xml:"package,attr"`
	ContentDesc string    `xml:"content-desc,attr"`
	Checkable   string    `xml:"checkable,attr"`
	Checked     string    `xml:"checked,attr"`
	Clickable   string    `xml:"clickable,attr"`
	Enabled     string    `xml:"enabled,attr"`
	Focusable   string    `xml:"focusable,attr"`
	Scrollable  string    `xml:"scrollable,attr"`
	LongClick   string    `xml:"long-clickable,attr"`
	Bounds      string    `xml:"bounds,attr"`
	Nodes       []xmlNode `xml:"node"`
}

type xmlHierarchy struct {
	Nodes []xmlNode `xml:"node"`
}

// ParseBounds parses "[x1,y1][x2,y2]" into corner coordinates and center (cx, cy).
func ParseBounds(bounds string) (x1, y1, x2, y2, cx, cy int, ok bool) {
	m := boundsRe.FindStringSubmatch(bounds)
	if len(m) != 5 {
		return 0, 0, 0, 0, 0, 0, false
	}
	x1, _ = strconv.Atoi(m[1])
	y1, _ = strconv.Atoi(m[2])
	x2, _ = strconv.Atoi(m[3])
	y2, _ = strconv.Atoi(m[4])
	if x2 < x1 || y2 < y1 {
		return 0, 0, 0, 0, 0, 0, false
	}
	return x1, y1, x2, y2, (x1 + x2) / 2, (y1 + y2) / 2, true
}

// PruneXML parses Android uiautomator XML and keeps only informative or interactive elements.
func PruneXML(rawXML string) ([]Element, error) {
	var h xmlHierarchy
	if err := xml.Unmarshal([]byte(rawXML), &h); err != nil {
		return nil, fmt.Errorf("parse uiautomator XML: %w", err)
	}
	var out []Element
	var walk func(n xmlNode)
	walk = func(n xmlNode) {
		text := strings.TrimSpace(n.Text)
		desc := strings.TrimSpace(n.ContentDesc)
		clickable := n.Clickable == "true" || n.LongClick == "true"
		checkable := n.Checkable == "true"
		scrollable := n.Scrollable == "true"
		editable := strings.Contains(strings.ToLower(n.Class), "edittext")
		enabled := n.Enabled != "false"

		keep := text != "" || desc != "" || clickable || checkable || scrollable || editable
		if keep {
			if _, _, _, _, cx, cy, ok := ParseBounds(n.Bounds); ok {
				shortClass := n.Class
				if idx := strings.LastIndex(shortClass, "."); idx >= 0 && idx+1 < len(shortClass) {
					shortClass = shortClass[idx+1:]
				}
				el := Element{
					UID:         "e" + strconv.Itoa(len(out)+1),
					Class:       shortClass,
					Text:        text,
					ContentDesc: desc,
					ResourceID:  strings.TrimSpace(n.ResourceID),
					Package:     strings.TrimSpace(n.Package),
					Bounds:      n.Bounds,
					CX:          cx,
					CY:          cy,
					Clickable:   clickable,
					Editable:    editable,
					Scrollable:  scrollable,
					Checkable:   checkable,
					Checked:     n.Checked == "true",
					Enabled:     enabled,
				}
				out = append(out, el)
			}
		}
		for _, child := range n.Nodes {
			walk(child)
		}
	}
	for _, root := range h.Nodes {
		walk(root)
	}
	return out, nil
}

// Dump captures a fresh compressed uiautomator dump via a unique /data/local/tmp file and cleans it up.
func Dump(ctx context.Context, runner adb.Runner, transport, canonicalID string) (Snapshot, error) {
	var randBytes [6]byte
	_, _ = rand.Read(randBytes[:])
	tmpPath := "/data/local/tmp/android-use-" + hex.EncodeToString(randBytes[:]) + ".xml"
	defer func() {
		_, _, _ = adb.ShellExec(context.Background(), runner, transport, "rm", "-f", tmpPath)
	}()

	out, stderr, err := adb.ShellExec(ctx, runner, transport, "uiautomator", "dump", "--compressed", tmpPath)
	combined := strings.TrimSpace(out + "\n" + stderr)
	if strings.Contains(strings.ToLower(combined), "could not get idle state") {
		return Snapshot{}, errors.New("uiautomator could not get idle state (animation or blinking cursor active); fall back to screenshot and coordinate tap(x, y)")
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("uiautomator dump failed: %w (%s)", err, combined)
	}
	if !strings.Contains(strings.ToLower(combined), "dumped to:") {
		return Snapshot{}, fmt.Errorf("uiautomator did not report success (%s); fall back to screenshot", combined)
	}

	rawBytes, err := adb.ShellExecRaw(ctx, runner, transport, 8*1024*1024, "cat", tmpPath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read UI dump: %w", err)
	}
	elements, err := PruneXML(string(rawBytes))
	if err != nil {
		return Snapshot{}, err
	}

	focus := fetchCurrentFocus(ctx, runner, transport)
	return Snapshot{
		CanonicalID: canonicalID,
		Focus:       focus,
		Elements:    elements,
	}, nil
}

func fetchCurrentFocus(ctx context.Context, runner adb.Runner, transport string) string {
	out, _, err := adb.ShellExec(ctx, runner, transport, "sh", "-c", "dumpsys window | grep -E 'mCurrentFocus=|mFocusedApp=' | head -n 2")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}
