// Package scrape_progress folds anime_scraper's per-item events into a
// snapshot of each run, and answers the admin panel's questions about it:
// counts, the known-against-finished chart, an ETA, the work list as a tree,
// and what a retry of the failures would run.
package scrape_progress

import (
	"encoding/json"
	"fmt"
	"time"
)

// Event is one message from the scraper on scrape.runs.<run>.items. Fields
// are set according to Ev. Keep in step with anime_scraper's
// src/modules/progress/progress.types.ts.
type Event struct {
	V   int    `json:"v"`
	Ev  string `json:"ev"`
	Run string `json:"run"`
	Seq int64  `json:"seq"`
	// Ts is milliseconds since the epoch, by the scraper's clock.
	Ts int64 `json:"ts"`

	// item.*
	ID      string `json:"id"`
	Attempt int    `json:"attempt"`

	// item.queued
	Kind        string          `json:"kind"`
	Parent      *string         `json:"parent"`
	Label       string          `json:"label"`
	URL         string          `json:"url"`
	MaxAttempts int             `json:"maxAttempts"`
	Data        json.RawMessage `json:"data"`

	// item.started
	Worker int `json:"worker"`

	// item.finished
	Outcome  string   `json:"outcome"`
	Ms       int64    `json:"ms"`
	Warnings []string `json:"warnings"`

	// item.failed
	WillRetry  bool   `json:"willRetry"`
	Error      string `json:"error"`
	ErrorClass string `json:"errorClass"`

	// run.started
	Command string `json:"command"`
	Workers int    `json:"workers"`

	// run.summary
	Deduped int `json:"deduped"`

	// run.expected: how many items the run expects in all, and whether
	// that can still grow (Expected is then a floor).
	Expected int  `json:"expected"`
	More     bool `json:"more"`
}

const (
	EvRunStarted   = "run.started"
	EvItemQueued   = "item.queued"
	EvItemStarted  = "item.started"
	EvItemFinished = "item.finished"
	EvItemFailed   = "item.failed"
	EvRunSummary   = "run.summary"
	// EvRunExpected is sent by a scraper whose source can say how many items
	// the run will have (anime-scraper-go's AniList sync); the newest stands.
	// An older scraper-api drops it as unknown and folds the rest.
	EvRunExpected = "run.expected"
)

// SupportedVersion is the newest event version this folds. Newer events are
// still read -- additions are compatible -- but logged.
const SupportedVersion = 1

// Time is the event's timestamp.
func (e Event) Time() time.Time {
	return time.UnixMilli(e.Ts).UTC()
}

// DecodeEvent parses one message, refusing those that cannot be folded.
func DecodeEvent(b []byte) (Event, error) {
	var e Event
	if err := json.Unmarshal(b, &e); err != nil {
		return e, fmt.Errorf("decoding scrape event: %w", err)
	}
	if e.Run == "" || e.Ev == "" || e.Seq <= 0 {
		return e, fmt.Errorf("scrape event without run, ev or seq")
	}
	switch e.Ev {
	case EvItemQueued, EvItemStarted, EvItemFinished, EvItemFailed:
		if e.ID == "" {
			return e, fmt.Errorf("%s event without an item id", e.Ev)
		}
	case EvRunStarted, EvRunSummary, EvRunExpected:
	default:
		return e, fmt.Errorf("unknown scrape event %q", e.Ev)
	}
	return e, nil
}

// DecodeBatch decodes a batch of messages, setting aside those that cannot
// be folded: redelivering them would never help.
func DecodeBatch(payloads [][]byte) ([]Event, []error) {
	events := make([]Event, 0, len(payloads))
	var bad []error
	for _, p := range payloads {
		ev, err := DecodeEvent(p)
		if err != nil {
			bad = append(bad, err)
			continue
		}
		events = append(events, ev)
	}
	return events, bad
}
