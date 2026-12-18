package handlers

import (
	"gorm.io/gorm"
	"slices"
	"time"
	"vetapp-backend/internal/models"
)

func occupiedTimes(db *gorm.DB, zip, vet, day string, except uint) ([]models.Appointment, error) {
	var rows []models.Appointment
	err := db.Select("time", "vetapp_minutes").Where("sk=? AND vetname=? AND date2=? AND id<>? AND time<>''", zip, vet, day, except).Find(&rows).Error
	return rows, err
}

func minuteOfDay(value string) int {
	t, err := time.Parse("15:04", value)
	if err != nil {
		return -1
	}
	return t.Hour()*60 + t.Minute()
}

// Only starts snap to the calendar grid. A 45-minute service occupies
// its actual interval, including the second half-hour start.
func bookingWindow(p teamProfile, day, slot, branch string, minutes int, booked []models.Appointment) error {
	if !p.available(day, slot, branch) {
		return errShift
	}
	if slot == "" {
		return nil
	}
	start := minuteOfDay(slot)
	end := start + max(30, minutes)
	if start < 0 || end > 24*60 {
		return errShift
	}
	if len(p.Shifts) > 0 {
		d, _ := time.Parse("2006-01-02", day)
		if !slices.ContainsFunc(p.Shifts, func(s shift) bool {
			return (branch == "" || s.Branch == branch) && slices.Contains(s.Days, int(d.Weekday())) && minuteOfDay(s.Start) <= start && minuteOfDay(s.End) >= end
		}) {
			return errShift
		}
	}
	for _, a := range booked {
		other := minuteOfDay(a.Time)
		if other >= 0 && start < other+max(30, a.Minutes) && other < end {
			return errSlotTaken
		}
	}
	return nil
}
