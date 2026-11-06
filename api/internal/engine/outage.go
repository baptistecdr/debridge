package engine

import (
	"context"
	"errors"
	"net"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"
)

const (
	outageBaseDelay = 30 * time.Second
	outageMaxDelay  = 10 * time.Minute
	rateLimitDelay  = time.Minute
)

// AllDebrid error codes that concern the whole account or service, not one
// item: retrying another item would fail the same way.
var accountWideCodes = []alldebrid.ErrorCode{
	alldebrid.CodeAuthMissingAPIKey,
	alldebrid.CodeAuthBadAPIKey,
	alldebrid.CodeAuthBlocked,
	alldebrid.CodeAuthUserBanned,
	alldebrid.CodeMaintenance,
	alldebrid.CodeMustBePremium,
	alldebrid.CodeMagnetMustBePremium,
	alldebrid.CodeFreeTrialLimitReached,
	alldebrid.CodeNoServer,
	alldebrid.CodeMagnetTooManyActive,
}

// isOutage reports whether err affects every item rather than this one.
func isOutage(err error) bool {
	var o interface{ Outage() bool }
	if errors.As(err, &o) {
		return o.Outage()
	}
	if alldebrid.IsRateLimited(err) {
		return true
	}
	if _, ok := errors.AsType[*alldebrid.HTTPError](err); ok {
		return true // any non-200 answer: the service is unwell
	}
	for _, c := range accountWideCodes {
		if errors.Is(err, c) {
			return true
		}
	}
	var ne net.Error // DNS, connection refused, timeouts
	return errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded)
}

type outage struct {
	until    time.Time
	reason   string
	failures int
}

// Status describes a current outage, if any.
type Status struct {
	Outage      string    `json:"outage,omitempty"`
	PausedUntil time.Time `json:"pausedUntil,omitzero"`
}

func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.outage.reason == "" {
		return Status{}
	}
	return Status{Outage: e.outage.reason, PausedUntil: e.outage.until}
}

// enterOutage pauses the engine with exponential backoff and returns when
// it resumes.
func (e *Engine) enterOutage(err error) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	if now.Before(e.outage.until) {
		e.outage.reason = err.Error()
		return e.outage.until // another worker already paused us
	}
	e.outage.failures++
	e.m.Outages.Inc()
	// backoff stops doubling at its cap: a shift by the failure count would
	// overflow after a few hours of outage and stop pausing altogether.
	delay := min(backoff(outageBaseDelay, e.outage.failures), outageMaxDelay)
	if alldebrid.IsRateLimited(err) {
		delay = max(delay, rateLimitDelay)
	}
	e.outage.until, e.outage.reason = now.Add(delay), err.Error()
	return e.outage.until
}

// healthy ends an outage: AllDebrid and aria2 answer again. A success from a
// worker that started before the pause does not count: only once the pause
// has expired does a successful step prove the service is back.
func (e *Engine) healthy() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.now().Before(e.outage.until) {
		e.outage = outage{}
	}
}

func (e *Engine) pausedUntil() (time.Time, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.outage.until, e.now().Before(e.outage.until)
}
