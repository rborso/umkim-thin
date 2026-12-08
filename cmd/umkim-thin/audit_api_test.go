package main

import (
	"fmt"
	"testing"
)

func TestAuditRingBoundsAndOrder(t *testing.T) {
	auditRing.mu.Lock()
	auditRing.entries = nil
	auditRing.mu.Unlock()
	for i := 0; i < auditRingSize+20; i++ {
		recordAudit("admin", fmt.Sprintf("action-%d", i), "app", "")
	}
	if got := len(auditRing.entries); got != auditRingSize {
		t.Fatalf("ring length = %d, want %d", got, auditRingSize)
	}
	entries := auditEntries(10)
	if len(entries) != 10 {
		t.Fatalf("entries = %d, want 10", len(entries))
	}
	if entries[0].Action != "action-519" || entries[9].Action != "action-510" {
		t.Fatalf("order = %q..%q", entries[0].Action, entries[9].Action)
	}
	if entries := auditEntries(0); len(entries) != auditRingSize {
		t.Fatalf("default limit = %d, want %d", len(entries), auditRingSize)
	}
}
