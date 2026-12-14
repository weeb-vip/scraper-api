package scrape_progress

import "time"

// ScrapeRun is one scrape run: what the Job said about it, kept past the
// Job's 48h TTL, and what its progress events said.
type ScrapeRun struct {
	Name        string `gorm:"primaryKey"`
	Kind        string
	Summary     string
	TriggeredBy string
	CronJob     string
	Scheduled   bool
	// ReportsProgress: the run's scraper was set up to send progress events.
	// nil is unknown (a run recorded before this was), read as reporting;
	// saving nil keeps what is stored.
	ReportsProgress *bool
	Command         string
	Pod             string
	Workers         int
	CreatedAt       time.Time
	StartedAt       *time.Time
	LastEventAt     *time.Time
	EndedAt         *time.Time
	LastSeq         int64
	Deduped         int
	// Expected is the items the run expects in all, from its last
	// run.expected; nil when it sent none. ExpectedMore: that can still grow.
	// ExpectedSeq is the seq it came in, so an older one folded late never
	// replaces it.
	Expected     *int
	ExpectedMore bool
	ExpectedSeq  int64
	// Passes is the run's run.started, run.summary and run.expected events,
	// as JSON (see scrape_progress.Passes): a run can be several passes of
	// the scraper, each with its own. NULL for a run recorded before. The
	// fold derives EndedAt, Deduped and Expected from it, and counts the
	// passes started and ended.
	Passes        *string `gorm:"type:jsonb"`
	PassesStarted int
	PassesEnded   int
	// Events is how many events the fold has applied (redeliveries count
	// again): the run's size, which seq no longer says once it is seeded
	// from the clock.
	Events     int64
	Status     string
	Reason     string
	FinishedAt *time.Time
	UpdatedAt  time.Time
}

func (ScrapeRun) TableName() string { return "scrape_run" }

// Item states.
const (
	StateQueued   = "queued"
	StateRunning  = "running"
	StateRetrying = "retrying"
	StateOK       = "ok"
	StatePartial  = "partial"
	StateFailed   = "failed"
)

// ScrapeRunItem is one page a run queued, as of the last event about it.
type ScrapeRunItem struct {
	RunName     string `gorm:"primaryKey"`
	ID          string `gorm:"primaryKey"`
	Kind        string
	ParentID    *string
	Path        string
	Depth       int
	Label       string
	URL         string `gorm:"column:url"`
	Data        string `gorm:"type:jsonb"`
	State       string
	Attempt     int
	MaxAttempts int
	Worker      int
	QueuedAt    time.Time
	QueueSeq    int64
	StartedAt   *time.Time
	FinishedAt  *time.Time
	DurationMs  int64
	Error       string
	ErrorClass  string
	Warnings    string `gorm:"type:jsonb"`
	Attempts    string `gorm:"type:jsonb"`
	LastSeq     int64
	// Changed is the run's event count (scrape_run.events) when an event
	// last touched the item: what the live stream pages by. seq cannot, as an
	// older scraper restarts it in each process of a run. 0 for an item last
	// touched before this was kept; last_seq stands in for it then.
	Changed int64
	// Children is how many items this one queued directly, and
	// ProblemsBelow how many below it are failed or retrying. The fold keeps
	// them (see Fold); saving an item never overwrites them.
	Children      int
	ProblemsBelow int
}

func (ScrapeRunItem) TableName() string { return "scrape_run_item" }

// ItemRow is an item as a list returns it, with what the list needs to show
// it without another query per row.
type ItemRow struct {
	ScrapeRunItem
	// QueuePosition is 1-based, for queued and retrying items only.
	QueuePosition *int
	// Matches: the item itself passes the list's filter. False for an item
	// listed only because something below it does.
	Matches bool
}

// ItemPage is a page of items and how many the query matched in all.
type ItemPage struct {
	Rows  []ItemRow
	Total int
}

// ItemFilter narrows a list of items. Empty fields do not filter.
type ItemFilter struct {
	Kind   string
	States []string
	// Q matches the label or the URL, case-insensitively.
	Q string
}

// Active reports whether the filter narrows anything.
func (f ItemFilter) Active() bool {
	return f.Kind != "" || len(f.States) > 0 || f.Q != ""
}

// ItemQuery is a page of items.
type ItemQuery struct {
	Filter ItemFilter
	// Parent nil lists matching items anywhere in the run. Non-nil lists the
	// children of that item ("" for the run's top level), and with a filter,
	// those that match or have something matching below them.
	Parent *string
	// Sort: problems (default), queue, recent, az, active, finished, slowest.
	Sort   string
	Offset int
	Limit  int
}

// Subtree counts what is below an item, by state.
type Subtree struct {
	ByState map[string]int
	// Matching is how many below it pass the filter.
	Matching int
}

// StateCount is a count of one run's items of one kind in one state.
type StateCount struct {
	RunName string
	Kind    string
	State   string
	N       int
}

// Bucket counts items queued and finished in one time bucket of a run.
type Bucket struct {
	B        int
	Queued   int
	Finished int
	Failed   int
}
