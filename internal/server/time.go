package server

import "time"

var beijingLocation = loadBeijingLocation()

func loadBeijingLocation() *time.Location {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err == nil {
		return location
	}
	return time.FixedZone("Asia/Shanghai", 8*60*60)
}

func nowInBeijing() time.Time {
	return time.Now().In(beijingLocation)
}

func usagePeriodAt(now time.Time) string {
	return now.In(beijingLocation).Format("2006-01")
}

func usageResetDay(day int) int {
	if day < 1 || day > 28 {
		return 1
	}
	return day
}

func usagePeriodStart(now time.Time, resetDay int) time.Time {
	now = now.In(beijingLocation)
	resetDay = usageResetDay(resetDay)
	start := time.Date(now.Year(), now.Month(), resetDay, 0, 0, 0, 0, beijingLocation)
	if now.Before(start) {
		start = start.AddDate(0, -1, 0)
	}
	return start
}

func usagePeriodLabel(now time.Time, resetDay int) string {
	return usagePeriodStart(now, resetDay).Format("2006-01-02")
}

func nextUsageResetAt(now time.Time, resetDay int) time.Time {
	start := usagePeriodStart(now, resetDay)
	return start.AddDate(0, 1, 0)
}
