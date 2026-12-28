package lease

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samuel-adekunle/android-use/internal/config"
)

func TestMutualExclusionSubagentContinuityAndFIFO(t *testing.T) {
	now := time.Unix(1000, 0)
	m := NewManager(t.TempDir(), config.LeaseConfig{
		TTLSeconds:       60,
		WaitMS:           0,
		GraceSeconds:     45,
		WaiterTTLSeconds: 600,
	})
	m.Now = func() time.Time { return now }

	a := Caller{Agent: "agy", SessionID: "conv-a", RootSessionID: "conv-a"}
	aChild := Caller{Agent: "agy", SessionID: "sub-a1", RootSessionID: "conv-a"}
	b := Caller{Agent: "opencode", SessionID: "ses-b", RootSessionID: "ses-b"}
	c := Caller{Agent: "agy", SessionID: "conv-c", RootSessionID: "conv-c"}

	dec, err := m.AcquireOrRenew("DEV1", a, "tap", 0)
	if err != nil || !dec.Allowed {
		t.Fatalf("A should acquire: %+v, %v", dec, err)
	}
	// Subagent sharing root session continues seamlessly.
	dec, err = m.AcquireOrRenew("DEV1", aChild, "type", 0)
	if err != nil || !dec.Allowed {
		t.Fatalf("A subagent should reuse lease: %+v, %v", dec, err)
	}
	// B and C should be denied and queued FIFO #1, #2.
	decB, _ := m.AcquireOrRenew("DEV1", b, "tap", 0)
	if decB.Allowed || decB.QueuePosition != 1 {
		t.Fatalf("B expected denied at #1, got %+v", decB)
	}
	decC, _ := m.AcquireOrRenew("DEV1", c, "tap", 0)
	if decC.Allowed || decC.QueuePosition != 2 {
		t.Fatalf("C expected denied at #2, got %+v", decC)
	}
	// Independent device DEV2 must not block.
	decOther, _ := m.AcquireOrRenew("DEV2", b, "tap", 0)
	if !decOther.Allowed {
		t.Fatalf("DEV2 should be independent of DEV1: %+v", decOther)
	}
	// Release DEV1 promotes B to reservation grace window.
	rel, err := m.Release("DEV1", a, false)
	if err != nil || !rel.Released || rel.NextWaiter == nil || rel.NextWaiter.PeerKey != "opencode:ses-b" {
		t.Fatalf("unexpected release result: %+v, %v", rel, err)
	}
	// C cannot barge in during B's grace window.
	decC2, _ := m.AcquireOrRenew("DEV1", c, "tap", 0)
	if decC2.Allowed {
		t.Fatalf("C should be blocked by B's reservation: %+v", decC2)
	}
	// B claims its reservation.
	decB2, _ := m.AcquireOrRenew("DEV1", b, "tap", 0)
	if !decB2.Allowed {
		t.Fatalf("B should claim its reservation: %+v", decB2)
	}
	// B yields/releases via ReleaseBySession across DEV1 & DEV2.
	released, err := m.ReleaseBySession("ses-b", "opencode:ses-b")
	if err != nil || len(released) != 2 {
		t.Fatalf("expected 2 devices released for B, got %v (%v)", released, err)
	}
}

func TestHandoffAndExpiryAndYield(t *testing.T) {
	now := time.Unix(2000, 0)
	m := NewManager(t.TempDir(), config.LeaseConfig{
		TTLSeconds:       30,
		WaitMS:           0,
		GraceSeconds:     45,
		WaiterTTLSeconds: 600,
	})
	m.Now = func() time.Time { return now }

	a := Caller{Agent: "agy", SessionID: "a"}
	b := Caller{Agent: "opencode", SessionID: "b"}
	if dec, _ := m.AcquireOrRenew("DEV1", a, "snapshot", 0); !dec.Allowed {
		t.Fatal("A should acquire")
	}
	res, err := m.Handoff("DEV1", a, "opencode:b", 45, false)
	if err != nil || res.PeerKey != "opencode:b" {
		t.Fatalf("unexpected handoff: %+v, %v", res, err)
	}
	y, err := m.Yield("DEV1", b)
	if err != nil || !y.ClearedReservation {
		t.Fatalf("expected yield to clear reservation: %+v, %v", y, err)
	}
	if dec, _ := m.AcquireOrRenew("DEV1", a, "tap", 0); !dec.Allowed {
		t.Fatal("A should reacquire after B yielded")
	}
	now = now.Add(31 * time.Second)
	if dec, _ := m.AcquireOrRenew("DEV1", b, "tap", 0); !dec.Allowed {
		t.Fatal("B should acquire after A's TTL expired")
	}
}

func TestConcurrentAcquireRace(t *testing.T) {
	m := NewManager(t.TempDir(), config.LeaseConfig{
		TTLSeconds:       60,
		WaitMS:           0,
		GraceSeconds:     30,
		WaiterTTLSeconds: 600,
	})
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c := Caller{Agent: "agy", SessionID: "s-" + string(rune('a'+idx))}
			dec, err := m.AcquireOrRenew("RACE1", c, "tap", 0)
			if err != nil {
				t.Errorf("AcquireOrRenew error: %v", err)
				return
			}
			if dec.Allowed {
				winners.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("expected exactly 1 winner under contention, got %d", got)
	}
}
