package store

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestScheduleZones(t *testing.T) {
	for _, z := range ScheduleZones() {
		if _, err := time.LoadLocation(z); err != nil {
			t.Fatal(err)
		}
	}
	for _, zone := range []string{"", "Local", "../UTC", "/etc/localtime", "US/Eastern", "GMT"} {
		if err := (Schedule{Period: 1, Zone: zone, Cap: 1}).Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatal(zone, err)
		}
	}
}

func TestSchedulePlan(t *testing.T) {
	p := Schedule{Period: 60, Zone: "Europe/Berlin", Cap: 2}
	start := time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)
	if err := p.Plan(start.UnixMilli()); err != nil || p.NextAt != start.Add(time.Hour).UnixMilli() {
		t.Fatal(p.NextAt, err)
	}
	if got, err := p.LocalTime(); err != nil || got != "29.03.2026 03:30:00 +0200" {
		t.Fatal(got, err)
	}
	if err := p.Plan(math.MaxInt64); !errors.Is(err, ErrInvalid) {
		t.Fatal("переполнение срока", err)
	}
}
