package store

import (
	"math"
	"slices"
	"time"
	_ "time/tzdata"
)

type Schedule struct {
	ID, Period, Cap, Boundary, Cursor, NextAt int64
	Zone                                      string
}

func (p Schedule) Validate() error {
	if p.Period < 1 || p.Period > 525600 || p.Cap < 1 || !slices.Contains(ScheduleZones(), p.Zone) {
		return ErrInvalid
	}
	return nil
}

func (p Schedule) LocalTime() (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	loc, err := time.LoadLocation(p.Zone)
	if err != nil {
		return "", err
	}
	return time.UnixMilli(p.NextAt).In(loc).Format("02.01.2006 15:04:05 -0700"), nil
}

func (p *Schedule) Plan(now int64) error {
	if err := p.Validate(); err != nil {
		return err
	}
	interval := p.Period * 60000
	if now > math.MaxInt64-interval {
		return ErrInvalid
	}
	p.NextAt = now + interval
	_, err := p.LocalTime()
	return err
}
