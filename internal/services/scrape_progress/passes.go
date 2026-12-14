package scrape_progress

import (
	"encoding/json"
	"sort"
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
)

// A run can be several passes of the scraper under one SCRAPE_RUN: the
// AniList CronJob runs `sync anilist --kind anime; sync anilist --kind manga`
// in one pod, and each process sends its own run.started and run.summary.
// So a run.summary ends a pass, not necessarily the run, and a later
// run.started opens another.
//
// Passes are told apart by time, not seq: a scraper older than the
// run-global seq starts every process at seq 1, so a later pass's events can
// carry lower seqs than an earlier pass's. Within a pass the scraper's clock
// and seq agree; across passes the processes ran one after the other, so
// their timestamps order them. Markers are kept as sets keyed by (ts, seq),
// so a redelivered or out-of-order event changes nothing it should not.

// Mark is one run-level event kept to work out the run's passes.
type Mark struct {
	Seq int64 `json:"seq"`
	Ts  int64 `json:"ts"`
	// Deduped: a run.summary's count. N, More: a run.expected's.
	Deduped int  `json:"deduped,omitempty"`
	N       int  `json:"n,omitempty"`
	More    bool `json:"more,omitempty"`
}

func (m Mark) before(o Mark) bool {
	return m.Ts < o.Ts || (m.Ts == o.Ts && m.Seq < o.Seq)
}

// Passes is what scrape_run.passes keeps: every run.started and run.summary
// the run has had, and each pass's newest run.expected.
type Passes struct {
	Starts   []Mark `json:"starts"`
	Ends     []Mark `json:"ends"`
	Expected []Mark `json:"expected,omitempty"`
}

// readPasses reads the run's passes. A run recorded before passes were kept
// (passes NULL) starts from what its row says: its run.summary, if it had
// one, and its run.expected.
func readPasses(run *repo.ScrapeRun) *Passes {
	p := &Passes{}
	if run.Passes != nil {
		if json.Unmarshal([]byte(*run.Passes), p) == nil {
			return p
		}
		p = &Passes{}
	}
	if run.EndedAt != nil {
		p.Ends = append(p.Ends, Mark{Ts: run.EndedAt.UnixMilli(), Deduped: run.Deduped})
	}
	if run.Expected != nil {
		p.Expected = append(p.Expected, Mark{Seq: run.ExpectedSeq, N: *run.Expected, More: run.ExpectedMore})
	}
	return p
}

func addMark(list []Mark, m Mark) []Mark {
	for _, x := range list {
		if x.Seq == m.Seq && x.Ts == m.Ts {
			return list
		}
	}
	list = append(list, m)
	sort.Slice(list, func(i, j int) bool { return list[i].before(list[j]) })
	return list
}

// passOf is the index of the pass m falls in: the last start at or before
// it, or -1 before the first (or when no start was seen).
func (p *Passes) passOf(m Mark) int {
	i := sort.Search(len(p.Starts), func(i int) bool { return m.before(p.Starts[i]) })
	return i - 1
}

// note records a run-level event.
func (p *Passes) note(ev Event) {
	m := Mark{Seq: ev.Seq, Ts: ev.Ts}
	switch ev.Ev {
	case EvRunStarted:
		p.Starts = addMark(p.Starts, m)
	case EvRunSummary:
		m.Deduped = ev.Deduped
		p.Ends = addMark(p.Ends, m)
	case EvRunExpected:
		m.N, m.More = max(ev.Expected, 0), ev.More
		p.Expected = addMark(p.Expected, m)
	}
}

// expectedByPass is each pass's newest run.expected, keyed by pass index.
func (p *Passes) expectedByPass() map[int]Mark {
	out := map[int]Mark{}
	for _, m := range p.Expected {
		i := p.passOf(m)
		if cur, ok := out[i]; !ok || cur.before(m) {
			out[i] = m
		}
	}
	return out
}

// prune keeps only each pass's newest run.expected: a sync sends one per
// page of its query, and only the last says anything.
func (p *Passes) prune() {
	if len(p.Expected) <= 1 {
		return
	}
	keep := p.expectedByPass()
	list := make([]Mark, 0, len(keep))
	for _, m := range keep {
		list = append(list, m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].before(list[j]) })
	p.Expected = list
}

// ended is when the run ended, or nil while it has not: it has a
// run.summary, nothing it sent is later than its last one, and every pass
// that started has one.
func (p *Passes) ended(lastEventAt *time.Time) *time.Time {
	if len(p.Ends) == 0 {
		return nil
	}
	last := p.Ends[len(p.Ends)-1]
	if lastEventAt != nil && lastEventAt.UnixMilli() > last.Ts {
		// Something came after the last summary: another pass is running.
		return nil
	}
	closed := map[int]bool{}
	for _, m := range p.Ends {
		closed[p.passOf(m)] = true
	}
	for i := range p.Starts {
		if !closed[i] {
			return nil
		}
	}
	return ptr(time.UnixMilli(last.Ts).UTC())
}

// apply sets the run's fields the passes decide, and stores them.
func (p *Passes) apply(run *repo.ScrapeRun) {
	p.prune()
	run.EndedAt = p.ended(run.LastEventAt)
	run.PassesStarted, run.PassesEnded = len(p.Starts), len(p.Ends)
	deduped := 0
	for _, m := range p.Ends {
		deduped += m.Deduped
	}
	run.Deduped = deduped
	if len(p.Expected) > 0 {
		n, more := 0, false
		for _, m := range p.expectedByPass() {
			n += m.N
			more = more || m.More
		}
		run.Expected, run.ExpectedMore = ptr(n), more
	}
	run.Passes = ptr(mustJSON(p))
}
