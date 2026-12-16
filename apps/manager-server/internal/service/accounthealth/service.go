package accounthealth

import (
	"context"
	"time"
)

// Response is the account health payload.
type Response struct {
	WindowMS      int64     `json:"window_ms"`
	GeneratedAtMS int64     `json:"generated_at_ms"`
	Accounts      []Account `json:"accounts"`
}

// EventSource loads usage events in [sinceMS, untilMS].
type EventSource interface {
	LoadEvents(ctx context.Context, sinceMS, untilMS int64) ([]Event, error)
}

// Service evaluates account health over the last Window.
type Service struct {
	source EventSource
	now    func() time.Time
}

// New creates the service. A nil now defaults to time.Now.
func New(source EventSource, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{source: source, now: now}
}

// AccountHealth evaluates the last hour of usage events.
func (s *Service) AccountHealth(ctx context.Context) (Response, error) {
	now := s.now()
	untilMS := now.UnixMilli()
	sinceMS := untilMS - Window.Milliseconds()
	events, err := s.source.LoadEvents(ctx, sinceMS, untilMS)
	if err != nil {
		return Response{}, err
	}
	accounts := Evaluate(events)
	if accounts == nil {
		accounts = []Account{}
	}
	return Response{
		WindowMS:      Window.Milliseconds(),
		GeneratedAtMS: untilMS,
		Accounts:      accounts,
	}, nil
}
