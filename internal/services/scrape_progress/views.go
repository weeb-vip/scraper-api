package scrape_progress

import (
	"encoding/json"
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
)

// Below counts what is queued under an item (not the item itself).
type Below struct {
	Total    int `json:"total"`
	OK       int `json:"ok"`
	Partial  int `json:"partial"`
	Failed   int `json:"failed"`
	Running  int `json:"running"`
	Retrying int `json:"retrying"`
	Queued   int `json:"queued"`
	// Finished is ok + partial + failed.
	Finished int `json:"finished"`
	// Matching is how many below pass the list's filter.
	Matching int `json:"matching"`
}

// ItemView is an item as the API returns it.
type ItemView struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Parent      *string    `json:"parent"`
	Depth       int        `json:"depth"`
	Label       string     `json:"label"`
	URL         string     `json:"url"`
	State       string     `json:"state"`
	Attempt     int        `json:"attempt"`
	MaxAttempts int        `json:"maxAttempts"`
	Worker      int        `json:"worker,omitempty"`
	QueuedAt    time.Time  `json:"queuedAt"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
	DurationMs  int64      `json:"durationMs"`
	// Error is the last attempt's error, kept after a retry succeeds (the
	// admin panel shows it only while the item is not done).
	Error      string   `json:"error,omitempty"`
	ErrorClass string   `json:"errorClass,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	// QueuePosition is 1-based, for queued and retrying items.
	QueuePosition *int `json:"queuePosition,omitempty"`
	// Children is how many items this one queued directly.
	Children int    `json:"children"`
	Below    *Below `json:"below,omitempty"`
	// Matches is false for an item listed only because something below it
	// matches the filter. Omitted when no filter applies.
	Matches *bool `json:"matches,omitempty"`
	// Retryable: a failed item the retry endpoint can re-run.
	Retryable bool      `json:"retryable"`
	Attempts  []Attempt `json:"attempts,omitempty"`
	// LastSeq is the seq of the event that last changed the item.
	LastSeq int64 `json:"lastSeq"`
	// Changed is the live stream's cursor when the item last changed (see
	// Changes.Cursor).
	Changed int64 `json:"changed"`
}

func viewOf(item repo.ScrapeRunItem) ItemView {
	v := ItemView{
		ID:          item.ID,
		Kind:        item.Kind,
		Parent:      item.ParentID,
		Depth:       item.Depth,
		Label:       item.Label,
		URL:         item.URL,
		State:       item.State,
		Attempt:     item.Attempt,
		MaxAttempts: item.MaxAttempts,
		Worker:      item.Worker,
		QueuedAt:    item.QueuedAt.UTC(),
		StartedAt:   utc(item.StartedAt),
		FinishedAt:  utc(item.FinishedAt),
		DurationMs:  item.DurationMs,
		Error:       item.Error,
		ErrorClass:  item.ErrorClass,
		Retryable:   item.State == repo.StateFailed && retryKinds[item.Kind],
		Children:    item.Children,
		LastSeq:     item.LastSeq,
		Changed:     item.Changed,
	}
	if v.Changed == 0 {
		v.Changed = item.LastSeq
	}
	if item.Warnings != "" {
		_ = json.Unmarshal([]byte(item.Warnings), &v.Warnings)
	}
	return v
}

func rowView(row repo.ItemRow, filtered bool) ItemView {
	v := viewOf(row.ScrapeRunItem)
	v.QueuePosition = row.QueuePosition
	if filtered {
		m := row.Matches
		v.Matches = &m
	}
	return v
}

func belowOf(s repo.Subtree) *Below {
	b := &Below{
		OK:       s.ByState[repo.StateOK],
		Partial:  s.ByState[repo.StatePartial],
		Failed:   s.ByState[repo.StateFailed],
		Running:  s.ByState[repo.StateRunning],
		Retrying: s.ByState[repo.StateRetrying],
		Queued:   s.ByState[repo.StateQueued],
		Matching: s.Matching,
	}
	b.Finished = b.OK + b.Partial + b.Failed
	b.Total = b.Finished + b.Running + b.Retrying + b.Queued
	return b
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
