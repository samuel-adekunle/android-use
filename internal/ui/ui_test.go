package ui

import (
	"testing"
	"time"
)

func TestPruneXMLAndBounds(t *testing.T) {
	xmlData := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<hierarchy rotation="0">
  <node class="android.widget.FrameLayout" bounds="[0,0][1080,2400]" clickable="false">
    <node class="android.widget.LinearLayout" bounds="[0,0][1080,2400]" clickable="false">
      <node class="android.widget.TextView" text="Settings" content-desc="" resource-id="com.android.settings:id/title" package="com.android.settings" clickable="false" enabled="true" bounds="[48,120][300,200]" />
      <node class="android.widget.Button" text="Clear cache" clickable="true" enabled="true" bounds="[100,400][500,520]" />
      <node class="android.widget.EditText" text="" content-desc="Search" clickable="true" enabled="true" bounds="[100,600][980,720]" />
    </node>
  </node>
</hierarchy>`

	els, err := PruneXML(xmlData)
	if err != nil {
		t.Fatalf("PruneXML failed: %v", err)
	}
	if len(els) != 3 {
		t.Fatalf("expected 3 pruned elements, got %d: %+v", len(els), els)
	}
	if els[0].UID != "e1" || els[0].Text != "Settings" || els[0].CX != 174 || els[0].CY != 160 {
		t.Fatalf("unexpected element 0: %+v", els[0])
	}
	if !els[1].Clickable || els[1].UID != "e2" {
		t.Fatalf("unexpected element 1: %+v", els[1])
	}
	if !els[2].Editable || els[2].UID != "e3" {
		t.Fatalf("unexpected element 2: %+v", els[2])
	}
}

func TestCacheSnapshotIDAndInvalidation(t *testing.T) {
	c := NewCache(t.TempDir(), 50*time.Millisecond)
	snap, err := c.Save(Snapshot{
		CanonicalID: "SER1",
		Elements:    []Element{{UID: "e1", CX: 50, CY: 60}},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	el, err := c.ResolveElement("SER1", "e1", snap.SnapshotID)
	if err != nil || el.CX != 50 {
		t.Fatalf("ResolveElement failed: %+v, %v", el, err)
	}
	if _, err := c.ResolveElement("SER1", "e1", "wrong-id"); err == nil {
		t.Fatal("expected snapshot_id mismatch error")
	}
	c.Invalidate("SER1")
	if _, err := c.ResolveElement("SER1", "e1", ""); err == nil {
		t.Fatal("expected error after invalidation")
	}
}
