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
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	service.recordError(errorEvent{Message: "test"})
	entries, err := service.usage.listErrors()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d", len(entries))
	}
	_, offset := entries[0].At.Zone()
	if offset != 8*60*60 {
		t.Fatalf("offset = %d, want +08:00", offset)
	}
}

func TestUsagePeriodStartByResetDay(t *testing.T) {
	beforeReset := time.Date(2026, 11, 10, 16, 0, 0, 0, time.UTC) // 2026-11-11 00:00 Beijing
	if got := usagePeriodStart(beforeReset, 15); !got.Equal(time.Date(2026, 10, 15, 0, 0, 0, 0, beijingLocation)) {
		t.Fatalf("period start before reset = %v", got)
	}
	afterReset := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC) // 2026-11-16 00:00 Beijing
	if got := usagePeriodStart(afterReset, 15); !got.Equal(time.Date(2026, 11, 15, 0, 0, 0, 0, beijingLocation)) {
		t.Fatalf("period start after reset = %v", got)
	}
}
