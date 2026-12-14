package scrape_progress

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"go.uber.org/zap"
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
	// Legacy: made from a row folded before passes were kept, not from an
	// event; the event it stands for replaces it when it is redelivered.
	Legacy bool `json:"legacy,omitempty"`
}

func (m Mark) before(o Mark) bool {
	return m.Ts < o.Ts || (m.Ts == o.Ts && m.Seq < o.Seq)
}

// Passes is what scrape_run.passes keeps: every run.started and run.summary
// the run has had, each pass's newest run.expected, and the run's latest
// event (by time), which tells a restarted seq.
type Passes struct {
	Starts   []Mark `json:"starts"`
	Ends     []Mark `json:"ends"`
	Expected []Mark `json:"expected,omitempty"`
	Latest   *Mark  `json:"latest,omitempty"`
}

// readPasses reads the run's passes. A run recorded before passes were kept
// (passes NULL) starts from what its row says: its run.summary, if it had
// one, its run.expected, and its last event.
func readPasses(ctx context.Context, run *repo.ScrapeRun) *Passes {
	p := &Passes{}
	if run.Passes != nil {
		err := json.Unmarshal([]byte(*run.Passes), p)
		if err == nil {
			return p
		}
		logger.FromCtx(ctx).Warn("unreadable scrape_run.passes; folding on from the row",
			zap.String("run", run.Name), zap.Error(err))
		p = &Passes{}
	}
	if run.LastEventAt != nil {
		p.Latest = &Mark{Seq: run.LastSeq, Ts: run.LastEventAt.UnixMilli(), Legacy: true}
	}
	if run.EndedAt != nil {
		p.Ends = append(p.Ends, Mark{Seq: run.LastSeq, Ts: run.EndedAt.UnixMilli(), Deduped: run.Deduped, Legacy: true})
	}
	if run.Expected != nil {
		ts := int64(0)
		if run.LastEventAt != nil {
			ts = run.LastEventAt.UnixMilli()
		}
		p.Expected = append(p.Expected, Mark{Seq: run.ExpectedSeq, Ts: ts, N: *run.Expected, More: run.ExpectedMore, Legacy: true})
	}
	return p
}

// addMark adds m to the set, once. A legacy mark at m's time is the event
// m redelivered: m replaces it.
func addMark(list []Mark, m Mark) []Mark {
	for i, x := range list {
		if x.Seq == m.Seq && x.Ts == m.Ts {
			return list
		}
		if x.Legacy && x.Ts == m.Ts {
			list[i] = m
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

// note records an event.
func (p *Passes) note(ev Event) {
	m := Mark{Seq: ev.Seq, Ts: ev.Ts}
	if p.Latest == nil || p.Latest.Ts < m.Ts || (p.Latest.Ts == m.Ts && p.Latest.Seq < m.Seq) {
		latest := m
		p.Latest = &latest
	}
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
// Within a pass seq orders them (as the run's expected_seq did): a stale
// estimate folded late never replaces a newer one.
func (p *Passes) expectedByPass() map[int]Mark {
	out := map[int]Mark{}
	for _, m := range p.Expected {
		i := p.passOf(m)
		if cur, ok := out[i]; !ok || cur.Seq < m.Seq || (cur.Seq == m.Seq && cur.Ts < m.Ts) {
			out[i] = m
		}
	}
	return out
}

// prune keeps only each pass's newest run.expected: a sync sends one each
// time its estimate changes, and only the last says anything.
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

// ended is when the run's events say it ended, or nil while they do not:
// it has a run.summary, every pass that started has one, and no pass began
// after the last -- by a run.started, or, from a scraper that restarts seq
// at 1 in each process, by a later event with a lower seq than the summary's
// (a new process whose run.started was lost). A late event of the same
// process, or a clock a millisecond off, does not reopen it.
func (p *Passes) ended() *time.Time {
	if len(p.Ends) == 0 {
		return nil
	}
	last := p.Ends[len(p.Ends)-1]
	if l := p.Latest; l != nil && l.Ts > last.Ts && l.Seq < last.Seq {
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

// dropLegacyStarts drops a legacy start (one the migration guessed from a
// pass's first item) once the pass's own run.started is in: starts with no
// run.summary between them are one pass.
func (p *Passes) dropLegacyStarts() {
	if len(p.Starts) < 2 {
		return
	}
	var keep []Mark
	group := []Mark{}
	flush := func() {
		real := false
		for _, m := range group {
			real = real || !m.Legacy
		}
		for _, m := range group {
			if !real || !m.Legacy {
				keep = append(keep, m)
			}
		}
		group = group[:0]
	}
	e := 0
	for _, m := range p.Starts {
		ended := false
		for e < len(p.Ends) && p.Ends[e].before(m) {
			ended = true
			e++
		}
		if ended && len(group) > 0 {
			flush()
		}
		group = append(group, m)
	}
	flush()
	p.Starts = keep
}

// apply sets the run's fields the passes decide, and stores them.
func (p *Passes) apply(run *repo.ScrapeRun) {
	p.dropLegacyStarts()
	p.prune()
	run.EndedAt = p.ended()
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
