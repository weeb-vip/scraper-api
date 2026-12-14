package scrape_progress

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/scrape_progress"
	"github.com/weeb-vip/scraper-api/internal/services/scrape_jobs"
)

// ErrNotFound means the run, or the item, has no record.
var ErrNotFound = errors.New("no progress recorded")

// ErrInvalid is a bad query parameter.
var ErrInvalid = errors.New("invalid progress query")

// ScrapeProgressServiceImpl keeps and reports per-item progress of runs.
type ScrapeProgressServiceImpl interface {
	// Apply folds a batch of events, in the order given.
	Apply(ctx context.Context, events []Event) error
	// Summary is the run page's header numbers and chart, given what
	// Kubernetes says of the run's Job.
	Summary(ctx context.Context, name string, job JobState) (*Summary, error)
	Items(ctx context.Context, name string, req ItemsRequest) (*ItemsPage, error)
	Item(ctx context.Context, name, id string) (*ItemDetail, error)
	// Changes is what changed after the cursor since, for the live stream.
	Changes(ctx context.Context, name string, since int64, limit int, job JobState) (*Changes, error)
	// Decorate adds item counts and outcomes to runs from the cluster, and
	// keeps a record of each so it outlives its Job.
	Decorate(ctx context.Context, runs []scrape_jobs.Run) error
	// Archived returns recorded runs since a time that are not in present
	// (whose Jobs are gone).
	Archived(ctx context.Context, present []string, since time.Time, limit int) ([]scrape_jobs.Run, error)
	// ArchivedRun returns one run whose Job is gone, or ErrNotFound.
	ArchivedRun(ctx context.Context, name string) (*scrape_jobs.Run, error)
	MarkCancelled(ctx context.Context, name string) error
	// PlanRetry works out how to re-run a run's failed items (all, or those named).
	PlanRetry(ctx context.Context, name string, ids []string) (*RetryPlan, error)
	Prune(ctx context.Context, olderThan time.Duration) (int64, error)
}

// ScrapeProgressService is the Postgres-backed ScrapeProgressServiceImpl.
type ScrapeProgressService struct {
	Repository repo.ScrapeProgressRepositoryImpl
	now        func() time.Time
}

func NewScrapeProgressService(r repo.ScrapeProgressRepositoryImpl) ScrapeProgressServiceImpl {
	return &ScrapeProgressService{Repository: r, now: time.Now}
}

func (s *ScrapeProgressService) Apply(ctx context.Context, events []Event) error {
	byRun := map[string][]Event{}
	var runs []string
	for _, ev := range events {
		if _, ok := byRun[ev.Run]; !ok {
			runs = append(runs, ev.Run)
		}
		byRun[ev.Run] = append(byRun[ev.Run], ev)
	}
	for _, run := range runs {
		evs := byRun[run]
		sort.SliceStable(evs, func(i, j int) bool { return evs[i].Seq < evs[j].Seq })
		err := s.Repository.Fold(ctx, run, BatchIDs(evs), func(r *repo.ScrapeRun, items map[string]*repo.ScrapeRunItem) ([]*repo.ScrapeRunItem, error) {
			return FoldBatchCtx(ctx, r, items, evs), nil
		})
		if err != nil {
			return fmt.Errorf("folding %d events for %s: %w", len(evs), run, err)
		}
	}
	return nil
}

// JobState is what the run's Job says, which the events alone cannot: a
// run.summary ends a pass, and only the Job knows whether another follows.
type JobState struct {
	// FinishedAt is when the Job finished, if it has.
	FinishedAt *time.Time
	// Running: the Job is pending or running. Its run is then never
	// reported finished, whatever its events say.
	Running bool
	// CreatedAt is when the Job was made: the run's start when its events
	// do not say.
	CreatedAt time.Time
}

// Ended is whether the run has ended, and when, by its events and its Job
// together: the one answer the summary, the live stream and the runs list
// give. A Job that is pending or running has not ended, whatever the events
// say (a run.summary ends a pass, and another may follow). Otherwise the
// last pass's run.summary ends it; failing that, a Job that finished ends
// it at the run's last event (the pod went without a summary: killed, OOM),
// or at the Job's end when it sent none.
func Ended(run *repo.ScrapeRun, job JobState) (bool, *time.Time) {
	if job.Running {
		return false, nil
	}
	if run != nil && run.EndedAt != nil {
		return true, utc(run.EndedAt)
	}
	if job.FinishedAt != nil {
		if run != nil && run.LastEventAt != nil {
			return true, utc(run.LastEventAt)
		}
		return true, utc(job.FinishedAt)
	}
	return false, nil
}

// KindCounts is one kind's counts.
type KindCounts struct {
	Kind string `json:"kind"`
	Counts
}

// Summary is everything the run page shows above its work list.
type Summary struct {
	Run string `json:"run"`
	// HasEvents is false for a run whose scraper sent none (NATS was off, or
	// the run predates progress events): the page falls back to the log.
	HasEvents bool `json:"hasEvents"`
	// Live: events are still expected.
	Live        bool         `json:"live"`
	StartedAt   *time.Time   `json:"startedAt,omitempty"`
	LastEventAt *time.Time   `json:"lastEventAt,omitempty"`
	EndedAt     *time.Time   `json:"endedAt,omitempty"`
	Workers     int          `json:"workers"`
	Counts      Counts       `json:"counts"`
	ByKind      []KindCounts `json:"byKind"`
	// Series is the known-against-finished chart, oldest first.
	Series     []Point `json:"series"`
	StepSecond int     `json:"stepSeconds"`
	Window     Window  `json:"window"`
	// ThroughputPerMin is items finished per minute over the window.
	ThroughputPerMin float64 `json:"throughputPerMin"`
	Eta              Eta     `json:"eta"`
	// Deduped is how many repeat voice actors the scraper did not queue.
	Deduped int `json:"deduped"`
	// PassesStarted and PassesEnded count the scraper's passes (processes)
	// in the run that sent run.started and run.summary.
	PassesStarted int `json:"passesStarted"`
	PassesEnded   int `json:"passesEnded"`
	// Expected is how many items the run expects in all, when its scraper
	// could say (an AniList sync); absent otherwise. ExpectedMore: it can
	// still grow, so it is a floor ("at least").
	Expected     *int `json:"expected,omitempty"`
	ExpectedMore bool `json:"expectedMore"`
	// LastSeq is the newest event's seq.
	LastSeq int64 `json:"lastSeq"`
	// Cursor lets the live stream send only what changed after this (its
	// since).
	Cursor int64 `json:"cursor"`
}

var kindOrder = map[string]int{"season": 0, "listing": 1, "anime": 2, "manga": 3, "cast": 4, "manga_cast": 5, "episodes": 6, "character": 7, "person": 8, "anilist": 9, "mangadex": 10, "mangaupdates": 11}

func (s *ScrapeProgressService) Summary(ctx context.Context, name string, job JobState) (*Summary, error) {
	run, err := s.Repository.GetRun(ctx, name)
	if err != nil {
		return nil, err
	}
	out := &Summary{Run: name, ByKind: []KindCounts{}, Series: []Point{}}
	if run == nil || run.LastSeq == 0 {
		return out, nil
	}
	out.HasEvents = true
	out.StartedAt, out.LastEventAt = utc(run.StartedAt), utc(run.LastEventAt)
	out.Workers, out.Deduped, out.LastSeq, out.Cursor = run.Workers, run.Deduped, run.LastSeq, run.Events
	out.PassesStarted, out.PassesEnded = run.PassesStarted, run.PassesEnded
	out.Expected, out.ExpectedMore = run.Expected, run.ExpectedMore

	counts, err := s.Repository.StateCounts(ctx, []string{name})
	if err != nil {
		return nil, err
	}
	kinds := map[string]*KindCounts{}
	for _, c := range counts {
		out.Counts.Add(c.State, c.N)
		k, ok := kinds[c.Kind]
		if !ok {
			k = &KindCounts{Kind: c.Kind}
			kinds[c.Kind] = k
		}
		k.Add(c.State, c.N)
	}
	for _, k := range kinds {
		out.ByKind = append(out.ByKind, *k)
	}
	sort.Slice(out.ByKind, func(i, j int) bool { return kindOrder[out.ByKind[i].Kind] < kindOrder[out.ByKind[j].Kind] })

	// The run's "now": the present while it runs, its end once it has ended.
	now := s.now().UTC()
	ended, endedAt := Ended(run, job)
	end := now
	if ended {
		end = *endedAt
	}
	if ended && run.EndedAt != nil {
		out.EndedAt = utc(run.EndedAt)
	}
	out.Live = !ended
	// From the run's first event; failing that the Job's creation, its last
	// event, or now.
	var start time.Time
	switch {
	case run.StartedAt != nil:
		start = run.StartedAt.UTC()
	case !job.CreatedAt.IsZero():
		start = job.CreatedAt.UTC()
	case run.LastEventAt != nil:
		start = run.LastEventAt.UTC()
	default:
		start = now
	}
	out.StartedAt = &start
	end = end.UTC()
	if end.Before(start) {
		end = start
	}

	out.StepSecond = SeriesStep(end.Sub(start))
	buckets, err := s.Repository.Buckets(ctx, name, start, out.StepSecond)
	if err != nil {
		return nil, err
	}
	out.Series = BuildSeries(start, end, out.StepSecond, buckets)

	queued, finished, err := s.Repository.WindowCounts(ctx, name, end.Add(-WindowLength))
	if err != nil {
		return nil, err
	}
	out.Window = Window{Seconds: int(WindowLength.Seconds()), Queued: queued, Finished: finished}
	out.ThroughputPerMin = Throughput(out.Window, end.Sub(start))
	out.Eta = Estimate(out.Counts, out.Window, out.ThroughputPerMin, ended, end.Sub(start))
	return out, nil
}

// ItemsRequest is the query string of GET /{name}/items.
type ItemsRequest struct {
	Kind string
	// State: all, problems, failed, running, queued, done, or a
	// comma-separated list of raw states.
	State string
	Q     string
	// Parent: absent for a flat list; "root" for the top level; an item id
	// for its children.
	Parent    string
	HasParent bool
	// Sort: problems (the default), queue, recent, az, active, finished or
	// slowest -- see repo.Sorts.
	Sort   string
	Cursor string
	Limit  int
}

// ItemsPage is a page of items.
type ItemsPage struct {
	Items      []ItemView `json:"items"`
	Total      int        `json:"total"`
	NextCursor string     `json:"nextCursor,omitempty"`
	// Filtered: a kind, state or search narrowed the list.
	Filtered bool `json:"filtered"`
}

var stateFilters = map[string][]string{
	"":         nil,
	"all":      nil,
	"problems": {repo.StateFailed, repo.StateRetrying, repo.StatePartial},
	"failed":   {repo.StateFailed},
	"running":  {repo.StateRunning},
	"queued":   {repo.StateQueued, repo.StateRetrying},
	"done":     {repo.StateOK, repo.StatePartial},
}

var rawStates = map[string]bool{repo.StateQueued: true, repo.StateRunning: true, repo.StateRetrying: true, repo.StateOK: true, repo.StatePartial: true, repo.StateFailed: true}

// validSort: empty (the default), or one of the repository's sorts.
func validSort(sort string) bool {
	_, ok := repo.Sorts[sort]
	return ok || sort == ""
}

func parseStates(state string) ([]string, error) {
	if states, ok := stateFilters[state]; ok {
		return states, nil
	}
	var out []string
	for _, st := range strings.Split(state, ",") {
		st = strings.TrimSpace(st)
		if !rawStates[st] {
			return nil, fmt.Errorf("%w: state %q", ErrInvalid, st)
		}
		out = append(out, st)
	}
	return out, nil
}

func (s *ScrapeProgressService) Items(ctx context.Context, name string, req ItemsRequest) (*ItemsPage, error) {
	states, err := parseStates(req.State)
	if err != nil {
		return nil, err
	}
	if !validSort(req.Sort) {
		return nil, fmt.Errorf("%w: sort %q", ErrInvalid, req.Sort)
	}
	if req.Kind != "" && !validKind(req.Kind) {
		return nil, fmt.Errorf("%w: kind %q", ErrInvalid, req.Kind)
	}
	offset := 0
	if req.Cursor != "" {
		offset, err = strconv.Atoi(req.Cursor)
		if err != nil || offset < 0 {
			return nil, fmt.Errorf("%w: cursor", ErrInvalid)
		}
	}
	limit := req.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := repo.ItemQuery{
		Filter: repo.ItemFilter{Kind: req.Kind, States: states, Q: strings.TrimSpace(req.Q)},
		Sort:   req.Sort,
		Offset: offset,
		Limit:  limit,
	}
	if req.HasParent {
		parent := req.Parent
		if parent == "root" {
			parent = ""
		}
		q.Parent = &parent
	}

	found, err := s.Repository.ListItems(ctx, name, q)
	if err != nil {
		return nil, err
	}
	rows := found.Rows
	page := &ItemsPage{Items: make([]ItemView, 0, len(rows)), Total: found.Total, Filtered: q.Filter.Active()}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		page.Items = append(page.Items, rowView(row, page.Filtered))
		if row.Children > 0 {
			ids = append(ids, row.ID)
		}
	}
	subtrees, err := s.Repository.Subtrees(ctx, name, ids, q.Filter)
	if err != nil {
		return nil, err
	}
	for i := range page.Items {
		if st, ok := subtrees[page.Items[i].ID]; ok {
			page.Items[i].Below = belowOf(st)
		}
	}
	if offset+len(rows) < page.Total {
		page.NextCursor = strconv.Itoa(offset + len(rows))
	}
	return page, nil
}

func validKind(kind string) bool {
	_, ok := kindOrder[kind]
	return ok || kind == "page"
}

// ItemDetail is one item with its attempts, and the items above it.
type ItemDetail struct {
	Item ItemView `json:"item"`
	// Path is its ancestors, the top first.
	Path []ItemView `json:"path"`
	// ChildrenByKind counts what it queued directly.
	ChildrenByKind map[string]int `json:"childrenByKind"`
}

func (s *ScrapeProgressService) Item(ctx context.Context, name, id string) (*ItemDetail, error) {
	items, err := s.Repository.GetItems(ctx, name, []string{id})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, ErrNotFound
	}
	item := items[0]
	view := viewOf(item)
	view.Attempts = readAttempts(&item)

	detail := &ItemDetail{Item: view, Path: []ItemView{}, ChildrenByKind: map[string]int{}}
	ancestors := strings.Split(item.Path, "/")
	ancestors = ancestors[:len(ancestors)-1]
	if len(ancestors) > 0 {
		found, err := s.Repository.GetItems(ctx, name, ancestors)
		if err != nil {
			return nil, err
		}
		byID := map[string]repo.ScrapeRunItem{}
		for _, a := range found {
			byID[a.ID] = a
		}
		for _, aid := range ancestors {
			if a, ok := byID[aid]; ok {
				detail.Path = append(detail.Path, viewOf(a))
			}
		}
	}
	if item.Children > 0 {
		if detail.ChildrenByKind, err = s.Repository.ChildKinds(ctx, name, id); err != nil {
			return nil, err
		}
	}
	return detail, nil
}

// Changes is the payload of the live stream's progress event.
type Changes struct {
	// Cursor is where the next request carries on from (its since). It is
	// the run's event count, which only grows: seq cannot serve, as an older
	// scraper restarts it in each process of a run.
	Cursor int64 `json:"cursor"`
	// LastSeq is the newest event's seq.
	LastSeq int64      `json:"lastSeq"`
	Counts  Counts     `json:"counts"`
	Items   []ItemView `json:"items"`
	// More: there were more changes than sent; refetch rather than patch.
	More bool `json:"more"`
	// Ended: as the summary says (see Ended).
	Ended bool `json:"ended"`
}

func (s *ScrapeProgressService) Changes(ctx context.Context, name string, since int64, limit int, job JobState) (*Changes, error) {
	run, err := s.Repository.GetRun(ctx, name)
	if err != nil {
		return nil, err
	}
	out := &Changes{Cursor: since, Items: []ItemView{}}
	if run == nil || run.Events <= since {
		return out, nil
	}
	out.Cursor, out.LastSeq = run.Events, run.LastSeq
	out.Ended, _ = Ended(run, job)
	counts, err := s.Repository.StateCounts(ctx, []string{name})
	if err != nil {
		return nil, err
	}
	for _, c := range counts {
		out.Counts.Add(c.State, c.N)
	}
	rows, err := s.Repository.ItemsSince(ctx, name, since, limit+1)
	if err != nil {
		return nil, err
	}
	if len(rows) > limit {
		out.More = true
		rows = rows[:limit]
	}
	for _, row := range rows {
		out.Items = append(out.Items, rowView(row, false))
	}
	return out, nil
}

func briefOf(c Counts) *scrape_jobs.RunProgress {
	return &scrape_jobs.RunProgress{
		Known: c.Known, Done: c.Done, Partial: c.Partial, Failed: c.Failed,
		Running: c.Running, Retrying: c.Retrying, Queued: c.Queued,
	}
}

func (s *ScrapeProgressService) Decorate(ctx context.Context, runs []scrape_jobs.Run) error {
	if len(runs) == 0 {
		return nil
	}
	names := make([]string, len(runs))
	for i, r := range runs {
		names[i] = r.Name
	}
	stored, err := s.Repository.GetRuns(ctx, names)
	if err != nil {
		return err
	}
	counts, err := s.Repository.StateCounts(ctx, names)
	if err != nil {
		return err
	}
	byRun := map[string]*Counts{}
	for _, c := range counts {
		if byRun[c.RunName] == nil {
			byRun[c.RunName] = &Counts{}
		}
		byRun[c.RunName].Add(c.State, c.N)
	}

	var changed []repo.ScrapeRun
	for i := range runs {
		run := &runs[i]
		rec := stored[run.Name]
		status := ""
		if rec != nil {
			status = rec.Status
		}
		if c := byRun[run.Name]; c != nil {
			run.Progress = briefOf(*c)
			run.Progress.Outcome, run.Progress.OutcomeText = OutcomeOf(run.Status, status, *c)
		}
		if meta := metaOf(*run); rec == nil || metaChanged(*rec, meta) {
			changed = append(changed, meta)
		}
	}
	return s.Repository.SaveRunMeta(ctx, changed)
}

func metaOf(run scrape_jobs.Run) repo.ScrapeRun {
	meta := repo.ScrapeRun{
		Name:            run.Name,
		Kind:            run.Kind,
		Summary:         run.Summary,
		TriggeredBy:     run.TriggeredBy,
		CronJob:         run.CronJob,
		Scheduled:       run.Scheduled,
		ReportsProgress: &run.ReportsProgress,
		Command:         strings.Join(run.Command, " "),
		Pod:             run.Pod,
		CreatedAt:       run.CreatedAt,
		FinishedAt:      run.FinishedAt,
	}
	if run.Status == scrape_jobs.StatusSucceeded || run.Status == scrape_jobs.StatusFailed {
		meta.Status = string(run.Status)
		meta.Reason = run.Reason
	}
	return meta
}

func metaChanged(rec repo.ScrapeRun, meta repo.ScrapeRun) bool {
	return rec.Summary != meta.Summary || rec.Kind != meta.Kind || rec.TriggeredBy != meta.TriggeredBy ||
		rec.Scheduled != meta.Scheduled || progressChanged(rec.ReportsProgress, meta.ReportsProgress) ||
		(meta.Pod != "" && rec.Pod != meta.Pod) ||
		(meta.Status != "" && rec.Status != meta.Status) ||
		(meta.Command != "" && rec.Command != meta.Command) ||
		!rec.CreatedAt.Equal(meta.CreatedAt)
}

// progressChanged: meta says something about reporting that rec does not.
// A nil meta says nothing.
func progressChanged(rec, meta *bool) bool {
	return meta != nil && (rec == nil || *rec != *meta)
}

// reportsProgress reads a recorded run's flag; unknown is read as reporting,
// as the run page did before runs said.
func reportsProgress(rec repo.ScrapeRun) bool {
	return rec.ReportsProgress == nil || *rec.ReportsProgress
}

func (s *ScrapeProgressService) archivedRun(rec repo.ScrapeRun, c *Counts) scrape_jobs.Run {
	run := scrape_jobs.Run{
		Name:            rec.Name,
		Kind:            rec.Kind,
		Summary:         rec.Summary,
		CronJob:         rec.CronJob,
		Scheduled:       rec.Scheduled,
		TriggeredBy:     rec.TriggeredBy,
		ReportsProgress: reportsProgress(rec),
		Status:          scrape_jobs.Status(rec.Status),
		Reason:          rec.Reason,
		CreatedAt:       rec.CreatedAt,
		FinishedAt:      rec.FinishedAt,
		Pod:             rec.Pod,
		Archived:        true,
	}
	if rec.Command != "" {
		run.Command = strings.Fields(rec.Command)
	}
	if run.Status == "" {
		run.Status = scrape_jobs.StatusUnknown
	}
	if run.FinishedAt == nil {
		// The Job is gone: its run ended when the events (or the Job) say.
		if ended, at := Ended(&rec, JobState{FinishedAt: rec.FinishedAt}); ended {
			run.FinishedAt = at
		}
	}
	if c != nil {
		run.Progress = briefOf(*c)
		run.Progress.Outcome, run.Progress.OutcomeText = OutcomeOf(run.Status, rec.Status, *c)
	}
	return run
}

func (s *ScrapeProgressService) Archived(ctx context.Context, present []string, since time.Time, limit int) ([]scrape_jobs.Run, error) {
	recs, err := s.Repository.RecentRuns(ctx, since, limit+len(present))
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{}
	for _, n := range present {
		skip[n] = true
	}
	var keep []repo.ScrapeRun
	var names []string
	for _, rec := range recs {
		if !skip[rec.Name] && rec.Summary != "" {
			keep = append(keep, rec)
			names = append(names, rec.Name)
		}
	}
	if len(keep) > limit {
		keep, names = keep[:limit], names[:limit]
	}
	counts, err := s.Repository.StateCounts(ctx, names)
	if err != nil {
		return nil, err
	}
	byRun := map[string]*Counts{}
	for _, c := range counts {
		if byRun[c.RunName] == nil {
			byRun[c.RunName] = &Counts{}
		}
		byRun[c.RunName].Add(c.State, c.N)
	}
	out := make([]scrape_jobs.Run, 0, len(keep))
	for _, rec := range keep {
		out = append(out, s.archivedRun(rec, byRun[rec.Name]))
	}
	return out, nil
}

func (s *ScrapeProgressService) ArchivedRun(ctx context.Context, name string) (*scrape_jobs.Run, error) {
	rec, err := s.Repository.GetRun(ctx, name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, ErrNotFound
	}
	counts, err := s.Repository.StateCounts(ctx, []string{name})
	if err != nil {
		return nil, err
	}
	var c *Counts
	if len(counts) > 0 {
		c = &Counts{}
		for _, sc := range counts {
			c.Add(sc.State, sc.N)
		}
	}
	run := s.archivedRun(*rec, c)
	return &run, nil
}

func (s *ScrapeProgressService) MarkCancelled(ctx context.Context, name string) error {
	rec, err := s.Repository.GetRun(ctx, name)
	if err != nil || rec == nil {
		return err
	}
	rec.Status = string(scrape_jobs.StatusCancelled)
	rec.Reason = "Cancelled from the admin panel"
	if rec.FinishedAt == nil {
		now := s.now().UTC()
		rec.FinishedAt = &now
	}
	return s.Repository.SaveRunMeta(ctx, []repo.ScrapeRun{*rec})
}

func (s *ScrapeProgressService) PlanRetry(ctx context.Context, name string, ids []string) (*RetryPlan, error) {
	rec, err := s.Repository.GetRun(ctx, name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, ErrNotFound
	}
	failed, err := s.Repository.FailedItems(ctx, name, ids)
	if err != nil {
		return nil, err
	}
	plan := PlanRetry(name, failed, concurrencyOf(rec.Command))
	return &plan, nil
}

func (s *ScrapeProgressService) Prune(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.Repository.Prune(ctx, s.now().Add(-olderThan))
}
