package scrape_progress

import (
	"encoding/json"
	"strings"
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
)

// Attempt is one try at an item, as kept in scrape_run_item.attempts.
type Attempt struct {
	N          int        `json:"n"`
	Worker     int        `json:"worker"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	Ms         int64      `json:"ms"`
	Outcome    string     `json:"outcome"` // running | ok | partial | error
	Error      string     `json:"error,omitempty"`
	ErrorClass string     `json:"errorClass,omitempty"`
	Warnings   []string   `json:"warnings,omitempty"`
}

func ptr[T any](v T) *T { return &v }

// FoldRun applies an event to the run's own fields.
func FoldRun(run *repo.ScrapeRun, ev Event) {
	p := readPasses(run)
	foldRun(run, p, ev)
	p.apply(run)
}

// foldRun applies an event to the run, noting run-level events in p; the
// caller applies p once the batch is folded.
func foldRun(run *repo.ScrapeRun, p *Passes, ev Event) {
	t := ev.Time()
	// The run started with the first thing it sent: the first pass's
	// run.started. A later pass's run.started never moves it.
	if run.StartedAt == nil || t.Before(*run.StartedAt) {
		run.StartedAt = ptr(t)
	}
	if run.LastEventAt == nil || t.After(*run.LastEventAt) {
		run.LastEventAt = ptr(t)
	}
	if ev.Seq > run.LastSeq {
		run.LastSeq = ev.Seq
	}
	run.Events++
	switch ev.Ev {
	case EvRunStarted:
		run.Workers = ev.Workers
		if run.Command == "" {
			run.Command = ev.Command
		}
	case EvRunExpected:
		run.ExpectedSeq = max(run.ExpectedSeq, ev.Seq)
	}
	p.note(ev)
}

// placeholder stands in for an item whose item.queued has not been folded
// -- with several replicas consuming, a later event can arrive first, and a
// scraper under load can drop one altogether. It takes what the event
// carries: the kind (else the id's prefix), and any label, URL, parent, data
// or attempt limit. parent is the item's parent, when known.
func placeholder(runName string, ev Event, parent *repo.ScrapeRunItem) *repo.ScrapeRunItem {
	kind := ev.Kind
	if kind == "" {
		kind = ev.ID
		if i := strings.IndexByte(kind, ':'); i > 0 {
			kind = kind[:i]
		}
	}
	item := &repo.ScrapeRunItem{
		RunName:     runName,
		ID:          ev.ID,
		Kind:        kind,
		Label:       ev.Label,
		URL:         ev.URL,
		Path:        ev.ID,
		State:       repo.StateQueued,
		MaxAttempts: max(ev.MaxAttempts, ev.Attempt, 1),
		QueuedAt:    ev.Time(),
		QueueSeq:    ev.Seq,
		Data:        "{}",
		Warnings:    "[]",
		Attempts:    "[]",
	}
	placeUnder(item, ev.Parent, parent)
	if len(ev.Data) > 0 && json.Valid(ev.Data) {
		item.Data = string(ev.Data)
	}
	return item
}

// placeUnder sets the item's parent, path and depth.
func placeUnder(item *repo.ScrapeRunItem, parentID *string, parent *repo.ScrapeRunItem) {
	item.ParentID = parentID
	item.Path = item.ID
	item.Depth = 0
	if parentID == nil {
		return
	}
	if parent != nil {
		item.Path = parent.Path + "/" + item.ID
		item.Depth = parent.Depth + 1
	} else {
		item.Path = *parentID + "/" + item.ID
		item.Depth = 1
	}
}

func readAttempts(item *repo.ScrapeRunItem) []Attempt {
	var out []Attempt
	if item.Attempts != "" {
		_ = json.Unmarshal([]byte(item.Attempts), &out)
	}
	return out
}

func attemptAt(list []Attempt, n int) ([]Attempt, int) {
	for i := range list {
		if list[i].N == n {
			return list, i
		}
	}
	list = append(list, Attempt{N: n, Outcome: "running"})
	return list, len(list) - 1
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

// FoldItem applies an item event to the item (nil when the run has not
// seen it yet) and returns the result. parent is the parent the event names,
// when the run knows it.
//
// Events are applied in seq order; an event older than the item's last one
// still fills in what it alone knows (an item's queue details, an attempt's
// history) but never moves the item's state backwards.
func FoldItem(runName string, item *repo.ScrapeRunItem, ev Event, parent *repo.ScrapeRunItem) *repo.ScrapeRunItem {
	if item == nil {
		item = placeholder(runName, ev, parent)
	}
	current := ev.Seq > item.LastSeq
	t := ev.Time()

	switch ev.Ev {
	case EvItemQueued:
		item.Kind = ev.Kind
		item.Label = ev.Label
		item.URL = ev.URL
		placeUnder(item, ev.Parent, parent)
		if ev.MaxAttempts > 0 {
			item.MaxAttempts = ev.MaxAttempts
		}
		if len(ev.Data) > 0 && json.Valid(ev.Data) {
			item.Data = string(ev.Data)
		}
		item.QueuedAt = t
		// A retry's place in the queue comes from its item.failed; only a
		// first queueing sets it here.
		if item.State == repo.StateQueued && (item.QueueSeq == 0 || ev.Seq < item.QueueSeq) {
			item.QueueSeq = ev.Seq
		}

	case EvItemStarted:
		attempts, i := attemptAt(readAttempts(item), ev.Attempt)
		attempts[i].Worker = ev.Worker
		attempts[i].StartedAt = ptr(t)
		item.Attempts = mustJSON(attempts)
		if current {
			item.State = repo.StateRunning
			item.Attempt = ev.Attempt
			item.Worker = ev.Worker
			item.StartedAt = ptr(t)
			item.FinishedAt = nil
		}

	case EvItemFinished:
		outcome := repo.StateOK
		if ev.Outcome == repo.StatePartial {
			outcome = repo.StatePartial
		}
		attempts, i := attemptAt(readAttempts(item), ev.Attempt)
		attempts[i].Ms = ev.Ms
		attempts[i].Outcome = outcome
		attempts[i].Warnings = ev.Warnings
		item.Attempts = mustJSON(attempts)
		if ev.Label != "" {
			item.Label = ev.Label
		}
		if current {
			item.State = outcome
			item.Attempt = max(item.Attempt, ev.Attempt)
			item.FinishedAt = ptr(t)
			item.DurationMs = ev.Ms
			if ev.Warnings == nil {
				ev.Warnings = []string{}
			}
			item.Warnings = mustJSON(ev.Warnings)
		}

	case EvItemFailed:
		attempts, i := attemptAt(readAttempts(item), ev.Attempt)
		attempts[i].Ms = ev.Ms
		attempts[i].Outcome = "error"
		attempts[i].Error = ev.Error
		attempts[i].ErrorClass = ev.ErrorClass
		item.Attempts = mustJSON(attempts)
		if current {
			item.Attempt = max(item.Attempt, ev.Attempt)
			item.Error = ev.Error
			item.ErrorClass = ev.ErrorClass
			item.DurationMs = ev.Ms
			if ev.WillRetry {
				// puppeteer-cluster puts a retry at the back of the queue.
				item.State = repo.StateRetrying
				item.QueueSeq = ev.Seq
				item.FinishedAt = nil
			} else {
				item.State = repo.StateFailed
				item.FinishedAt = ptr(t)
			}
		}
	}

	if current {
		item.LastSeq = ev.Seq
	}
	return item
}

// FoldBatch folds one run's events, in order, into the run and the items it
// already has, and returns every item the batch touched.
func FoldBatch(run *repo.ScrapeRun, items map[string]*repo.ScrapeRunItem, events []Event) []*repo.ScrapeRunItem {
	touched := map[string]bool{}
	var order []string
	passes := readPasses(run)
	for _, ev := range events {
		foldRun(run, passes, ev)
		if ev.ID == "" {
			continue
		}
		var parent *repo.ScrapeRunItem
		if ev.Parent != nil {
			parent = items[*ev.Parent]
		}
		items[ev.ID] = FoldItem(run.Name, items[ev.ID], ev, parent)
		if !touched[ev.ID] {
			touched[ev.ID] = true
			order = append(order, ev.ID)
		}
	}
	passes.apply(run)
	out := make([]*repo.ScrapeRunItem, 0, len(order))
	for _, id := range order {
		out = append(out, items[id])
	}
	return out
}

// BatchIDs is every item a batch of events needs loaded: the items
// themselves, and the parents of those it queues.
func BatchIDs(events []Event) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, ev := range events {
		add(ev.ID)
		if ev.Parent != nil {
			add(*ev.Parent)
		}
	}
	return ids
}
