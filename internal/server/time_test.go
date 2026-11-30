package server

import (
	"testing"
	"time"
)

func TestUsagePeriodUsesBeijingCalendar(t *testing.T) {
	beforeMidnightUTC := time.Date(2026, 11, 30, 15, 59, 0, 0, time.UTC)
	if got := usagePeriodAt(beforeMidnightUTC); got != "2026-11" {
		t.Fatalf("period before Beijing midnight = %q", got)
	}

	afterMidnightUTC := time.Date(2026, 11, 30, 16, 1, 0, 0, time.UTC)
	if got := usagePeriodAt(afterMidnightUTC); got != "2026-12" {
		t.Fatalf("period after Beijing midnight = %q", got)
	}
}

func TestErrorLogUsesBeijingTime(t *testing.T) {
	buffer := newErrorLogBuffer(10)
	buffer.add(errorEvent{Message: "test"})
	entries := buffer.list()
	if len(entries) != 1 {
		t.Fatalf("entries = %d", len(entries))
	}
	_, offset := entries[0].At.Zone()
	if offset != 8*60*60 {
		t.Fatalf("offset = %d, want +08:00", offset)
	}
}
