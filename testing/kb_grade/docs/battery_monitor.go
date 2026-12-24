// Package monitor watches the charging shelves and switches a shelf off when a pack gets too warm.
package monitor

import (
	"errors"
	"time"
)

const (
	warnTemp     = 45.0 // °C: a message to the duty technician
	cutTemp      = 58.0 // °C: the shelf loses power at once
	pollEvery    = 4 * time.Second
	maxMissed    = 3 // readings in a row that may fail before the shelf counts as lost
	coolDownTime = 25 * time.Minute
)

var errShelfLost = errors.New("shelf does not answer")

// Shelf is one charging shelf with up to twelve packs.
type Shelf struct {
	ID       int
	Packs    []Pack
	missed   int
	offUntil time.Time
}

// Pack is a battery pack on a shelf.
type Pack struct {
	Serial string
	Temp   float64
	Volts  float64
}

// Check reads one round of temperatures. It returns the serial number of the pack that caused a cut-off, or "".
func (s *Shelf) Check(read func(shelf int) ([]Pack, error), now time.Time) (string, error) {
	if now.Before(s.offUntil) {
		return "", nil // still cooling down
	}
	packs, err := read(s.ID)
	if err != nil {
		s.missed++
		if s.missed >= maxMissed {
			return "", errShelfLost
		}
		return "", nil
	}
	s.missed, s.Packs = 0, packs
	for _, p := range packs {
		if p.Temp >= cutTemp {
			s.offUntil = now.Add(coolDownTime)
			return p.Serial, nil
		}
	}
	return "", nil
}

// NeedsWarning lists the packs that are warm but not yet too warm.
func (s *Shelf) NeedsWarning() (out []string) {
	for _, p := range s.Packs {
		if p.Temp >= warnTemp && p.Temp < cutTemp {
			out = append(out, p.Serial)
		}
	}
	return out
}
