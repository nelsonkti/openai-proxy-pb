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
