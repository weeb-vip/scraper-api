package scrape_progress

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	metrics_lib "github.com/TempMee/go-metrics-lib"
	"github.com/weeb-vip/scraper-api/internal/db"
	"github.com/weeb-vip/scraper-api/metrics"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// FoldFunc folds a batch of events into a run and its items. It gets the run
// and the items the batch names (those that exist yet), and returns the items
// to save; it may change run in place.
type FoldFunc func(run *ScrapeRun, items map[string]*ScrapeRunItem) ([]*ScrapeRunItem, error)

// ScrapeProgressRepositoryImpl stores runs and their items.
type ScrapeProgressRepositoryImpl interface {
	// Fold runs fn in one transaction, with the run's row locked, so two
	// replicas folding the same run take turns. It keeps every item's
	// Children and ProblemsBelow in step with what fn changed.
	Fold(ctx context.Context, runName string, itemIDs []string, fn FoldFunc) error
	GetRun(ctx context.Context, name string) (*ScrapeRun, error)
	GetRuns(ctx context.Context, names []string) (map[string]*ScrapeRun, error)
	// RecentRuns returns runs created since, newest first.
	RecentRuns(ctx context.Context, since time.Time, limit int) ([]ScrapeRun, error)
	// SaveRunMeta records what the Job says about runs; event fields are untouched.
	SaveRunMeta(ctx context.Context, runs []ScrapeRun) error
	StateCounts(ctx context.Context, names []string) ([]StateCount, error)
	Buckets(ctx context.Context, run string, start time.Time, stepSeconds int) ([]Bucket, error)
	// WindowCounts: items queued, and items finished, after since.
	WindowCounts(ctx context.Context, run string, since time.Time) (queued int, finished int, err error)
	ListItems(ctx context.Context, run string, q ItemQuery) (*ItemPage, error)
	// ChildKinds counts an item's direct children by kind.
	ChildKinds(ctx context.Context, run, id string) (map[string]int, error)
	Subtrees(ctx context.Context, run string, ids []string, filter ItemFilter) (map[string]Subtree, error)
	GetItems(ctx context.Context, run string, ids []string) ([]ScrapeRunItem, error)
	// ItemsSince returns items changed after cursor (see ScrapeRunItem.Changed),
	// oldest change first.
	ItemsSince(ctx context.Context, run string, cursor int64, limit int) ([]ItemRow, error)
	// FailedItems returns the run's failed items, all of them or those named.
	FailedItems(ctx context.Context, run string, ids []string) ([]ScrapeRunItem, error)
	// Prune deletes runs not updated since before, with their items.
	Prune(ctx context.Context, before time.Time) (int64, error)
}

// ScrapeProgressRepository is the Postgres ScrapeProgressRepositoryImpl.
type ScrapeProgressRepository struct {
	db *db.DB
}

func NewScrapeProgressRepository(database *db.DB) ScrapeProgressRepositoryImpl {
	return &ScrapeProgressRepository{db: database}
}

func observe(start time.Time, table string, method metrics_lib.DatabaseMetricMethod, err error) {
	result := metrics_lib.Success
	if err != nil {
		result = metrics_lib.Error
	}
	_ = metrics.NewMetricsInstance().DatabaseMetric(float64(time.Since(start).Milliseconds()), metrics_lib.DatabaseMetricLabels{
		Service: "scraper-api",
		Table:   table,
		Method:  method,
		Result:  result,
	})
}

const saveBatch = 500

// runParam is the run in a fold's statements. A run the table's statistics
// have not seen yet -- every run, while its first burst is folded -- looks
// like a handful of rows, and the planner then reads the whole run to find
// a few items by key, on every batch. As a sub-select its value is unknown
// to the planner, which then goes by key.
const runParam = "(SELECT ?::text)"

// savedColumns is what saving an item over its row writes: all but the key
// and the counters, which only Fold's recount sets.
var savedColumns = []string{
	"kind", "parent_id", "path", "depth", "label", "url", "data", "state", "attempt", "max_attempts",
	"worker", "queued_at", "queue_seq", "started_at", "finished_at", "duration_ms", "error", "error_class",
	"warnings", "attempts", "last_seq", "changed",
}

// IsProblem: the state counts towards ProblemsBelow of the items above.
func IsProblem(state string) bool { return state == StateFailed || state == StateRetrying }

// Ancestors are the ids above an item, the top first, from its path.
func Ancestors(path string) []string {
	parts := strings.Split(path, "/")
	return parts[:len(parts)-1]
}

// placement is where an item sits in its run's tree, and whether it counts
// towards the ProblemsBelow of the items above it.
type placement struct {
	parent  string
	path    string
	depth   int
	problem bool
}

func placementOf(it *ScrapeRunItem) placement {
	p := placement{path: it.Path, depth: it.Depth, problem: IsProblem(it.State)}
	if it.ParentID != nil {
		p.parent = *it.ParentID
	}
	return p
}

// Move is an item whose path changed: what was below its old path moves
// below the new one.
type Move struct {
	From, To string
	Depth    int // added to the depth of everything moved
}

// Recounts works out what a fold that took items from before (absent: new)
// to changed disturbed: the items whose counters need counting again, and
// the subtrees to move. A new item sat at its bare id -- where items queued
// below it before it was known put themselves.
func Recounts(before map[string]placement, changed []*ScrapeRunItem) ([]string, []Move) {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	var moves []Move
	for _, it := range changed {
		now := placementOf(it)
		was, existed := before[it.ID]
		if !existed {
			was = placement{path: it.ID}
			add(it.ID)
		}
		if was.parent != now.parent {
			add(was.parent)
			add(now.parent)
		}
		if was.path != now.path {
			moves = append(moves, Move{From: was.path, To: now.path, Depth: now.depth - was.depth})
		}
		if was.path != now.path || was.problem != now.problem {
			for _, a := range Ancestors(was.path) {
				add(a)
			}
			for _, a := range Ancestors(now.path) {
				add(a)
			}
		}
	}
	return ids, moves
}

// analyzeAt are the run sizes, in events, at which a fold has the table's
// statistics brought up to date: a new run's first burst can outgrow what
// they say long before autovacuum looks, and the planner then reads the
// whole run for a few rows. Crossing each costs one ANALYZE (a sample, so
// quick however big the table).
var analyzeAt = []int64{1_000, 10_000, 100_000}

func (r *ScrapeProgressRepository) Fold(ctx context.Context, runName string, itemIDs []string, fn FoldFunc) (err error) {
	start := time.Now()
	defer func() { observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodUpdate, err) }()

	var eventsBefore, eventsAfter int64
	defer func() {
		for _, at := range analyzeAt {
			if err == nil && eventsBefore < at && eventsAfter >= at {
				// Best effort: stale statistics are slow, not wrong.
				_ = r.db.DB.WithContext(ctx).Exec("ANALYZE scrape_run_item").Error
				return
			}
		}
	}()
	return r.db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// A fold's statements are many and small; compiling them is not worth it.
		if err := tx.Exec("SET LOCAL jit = off").Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&ScrapeRun{Name: runName, CreatedAt: time.Now(), UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		var run ScrapeRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("name = ?", runName).First(&run).Error; err != nil {
			return err
		}
		items := map[string]*ScrapeRunItem{}
		before := map[string]placement{}
		if len(itemIDs) > 0 {
			var rows []ScrapeRunItem
			if err := tx.Where("run_name = "+runParam+" AND id IN ?", runName, itemIDs).Find(&rows).Error; err != nil {
				return err
			}
			for i := range rows {
				items[rows[i].ID] = &rows[i]
				before[rows[i].ID] = placementOf(&rows[i])
			}
		}
		eventsBefore = run.Events
		changed, err := fn(&run, items)
		if err != nil {
			return err
		}
		eventsAfter = run.Events
		run.UpdatedAt = time.Now()
		if err := tx.Save(&run).Error; err != nil {
			return err
		}
		upsert := clause.OnConflict{
			Columns:   []clause.Column{{Name: "run_name"}, {Name: "id"}},
			DoUpdates: clause.AssignmentColumns(savedColumns),
		}
		for i := 0; i < len(changed); i += saveBatch {
			end := min(i+saveBatch, len(changed))
			if err := tx.Clauses(upsert).Create(changed[i:end]).Error; err != nil {
				return err
			}
		}
		ids, moves := Recounts(before, changed)
		if err := move(tx, runName, moves); err != nil {
			return err
		}
		return recount(tx, runName, ids)
	})
}

// The fold's multi-row reads go one lookup per key or path (LATERAL ...
// OFFSET 0 keeps the planner from making that one scan of the whole run),
// and its writes go by key, from a VALUES list -- and only for rows that
// change, which during a burst of new items is next to none.

// setByID sets columns of the run's items from rows of (id, values...).
func setByID(tx *gorm.DB, run string, columns []string, types []string, rows [][]any) error {
	const chunk = 500
	sets := make([]string, len(columns))
	for i, c := range columns {
		sets[i] = c + " = v." + c
	}
	placeholder := "(?"
	for _, t := range types {
		placeholder += ", ?::" + t
	}
	placeholder += ")"
	for i := 0; i < len(rows); i += chunk {
		part := rows[i:min(i+chunk, len(rows))]
		values := make([]string, len(part))
		args := make([]any, 0, len(part)*(len(columns)+1)+1)
		for j, row := range part {
			values[j] = placeholder
			args = append(args, row...)
		}
		args = append(args, run)
		err := tx.Exec(`
			UPDATE scrape_run_item p SET `+strings.Join(sets, ", ")+`
			FROM (VALUES `+strings.Join(values, ", ")+`) AS v(id, `+strings.Join(columns, ", ")+`)
			WHERE p.run_name = `+runParam+` AND p.id = v.id`, args...).Error
		if err != nil {
			return err
		}
	}
	return nil
}

// move re-paths what was queued below items before their place in the tree
// was known.
func move(tx *gorm.DB, run string, moves []Move) error {
	var rows [][]any
	for i := 0; i < len(moves); i += 1000 {
		chunk := moves[i:min(i+1000, len(moves))]
		values := make([]string, len(chunk))
		args := make([]any, 0, 3*len(chunk)+1)
		for j, m := range chunk {
			values[j] = "(?::text, ?::text, ?::int)"
			args = append(args, m.From, m.To, m.Depth)
		}
		args = append(args, run)
		var found []struct {
			ID    string
			Path  string
			Depth int
		}
		err := tx.Raw(`
			SELECT x.id, m.dst || substr(x.path, char_length(m.src) + 1) AS path, x.depth + m.dd AS depth
			FROM (VALUES `+strings.Join(values, ", ")+`) AS m(src, dst, dd)
			CROSS JOIN LATERAL (
				SELECT x.id, x.path, x.depth FROM scrape_run_item x
				WHERE x.run_name = `+runParam+` AND x.path ~>~ (m.src || '/') AND x.path ~<~ (m.src || '0')
				OFFSET 0
			) x`, args...).Scan(&found).Error
		if err != nil {
			return err
		}
		for _, f := range found {
			rows = append(rows, []any{f.ID, f.Path, f.Depth})
		}
	}
	return setByID(tx, run, []string{"path", "depth"}, []string{"text", "int"}, rows)
}

// recount counts the items' Children and ProblemsBelow again, and writes
// those that changed. Problems are counted along an index of just the
// failed and retrying items, so even a season page with 100k items below it
// is cheap to count.
func recount(tx *gorm.DB, run string, ids []string) error {
	var rows [][]any
	for i := 0; i < len(ids); i += 1000 {
		chunk := ids[i:min(i+1000, len(ids))]
		var found []struct {
			ID            string
			Children      int
			ProblemsBelow int
			C             int
			PB            int
		}
		err := tx.Raw(`
			SELECT x.id, x.children, x.problems_below,
				(SELECT count(*) FROM scrape_run_item c WHERE c.run_name = x.run_name AND c.parent_id = x.id) AS c,
				(SELECT count(*) FROM scrape_run_item d WHERE `+below("d", "x")+` AND d.state IN ('failed', 'retrying')) AS pb
			FROM scrape_run_item x WHERE x.run_name = `+runParam+` AND x.id IN ?`, run, chunk).Scan(&found).Error
		if err != nil {
			return err
		}
		for _, f := range found {
			if f.Children != f.C || f.ProblemsBelow != f.PB {
				rows = append(rows, []any{f.ID, f.C, f.PB})
			}
		}
	}
	// A steady order, so two folds touching the same items lock them alike.
	sort.Slice(rows, func(a, b int) bool { return rows[a][0].(string) < rows[b][0].(string) })
	return setByID(tx, run, []string{"children", "problems_below"}, []string{"int", "int"}, rows)
}

func (r *ScrapeProgressRepository) GetRun(ctx context.Context, name string) (*ScrapeRun, error) {
	start := time.Now()
	var run ScrapeRun
	err := r.db.DB.WithContext(ctx).Where("name = ?", name).First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		observe(start, "scrape_run", metrics_lib.DatabaseMetricMethodSelect, nil)
		return nil, nil
	}
	observe(start, "scrape_run", metrics_lib.DatabaseMetricMethodSelect, err)
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (r *ScrapeProgressRepository) GetRuns(ctx context.Context, names []string) (map[string]*ScrapeRun, error) {
	out := map[string]*ScrapeRun{}
	if len(names) == 0 {
		return out, nil
	}
	start := time.Now()
	var runs []ScrapeRun
	err := r.db.DB.WithContext(ctx).Where("name IN ?", names).Find(&runs).Error
	observe(start, "scrape_run", metrics_lib.DatabaseMetricMethodSelect, err)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		out[runs[i].Name] = &runs[i]
	}
	return out, nil
}

func (r *ScrapeProgressRepository) RecentRuns(ctx context.Context, since time.Time, limit int) ([]ScrapeRun, error) {
	start := time.Now()
	var runs []ScrapeRun
	err := r.db.DB.WithContext(ctx).Where("created_at >= ?", since).Order("created_at DESC").Limit(limit).Find(&runs).Error
	observe(start, "scrape_run", metrics_lib.DatabaseMetricMethodSelect, err)
	return runs, err
}

func (r *ScrapeProgressRepository) SaveRunMeta(ctx context.Context, runs []ScrapeRun) error {
	if len(runs) == 0 {
		return nil
	}
	start := time.Now()
	now := time.Now()
	for i := range runs {
		runs[i].UpdatedAt = now
	}
	// Only the Job's side of the row: what the events said stays as it is.
	// An empty pod or status never overwrites a known one -- the pod and the
	// Job both disappear long before the run's record should.
	err := r.db.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "name"}},
		DoUpdates: clause.Set{
			{Column: clause.Column{Name: "kind"}, Value: gorm.Expr("EXCLUDED.kind")},
			{Column: clause.Column{Name: "summary"}, Value: gorm.Expr("EXCLUDED.summary")},
			{Column: clause.Column{Name: "triggered_by"}, Value: gorm.Expr("EXCLUDED.triggered_by")},
			{Column: clause.Column{Name: "cron_job"}, Value: gorm.Expr("EXCLUDED.cron_job")},
			{Column: clause.Column{Name: "scheduled"}, Value: gorm.Expr("EXCLUDED.scheduled")},
			{Column: clause.Column{Name: "reports_progress"}, Value: gorm.Expr("COALESCE(EXCLUDED.reports_progress, scrape_run.reports_progress)")},
			{Column: clause.Column{Name: "command"}, Value: gorm.Expr("CASE WHEN EXCLUDED.command <> '' THEN EXCLUDED.command ELSE scrape_run.command END")},
			{Column: clause.Column{Name: "created_at"}, Value: gorm.Expr("EXCLUDED.created_at")},
			{Column: clause.Column{Name: "pod"}, Value: gorm.Expr("CASE WHEN EXCLUDED.pod <> '' THEN EXCLUDED.pod ELSE scrape_run.pod END")},
			{Column: clause.Column{Name: "status"}, Value: gorm.Expr("CASE WHEN EXCLUDED.status <> '' THEN EXCLUDED.status ELSE scrape_run.status END")},
			{Column: clause.Column{Name: "reason"}, Value: gorm.Expr("CASE WHEN EXCLUDED.status <> '' THEN EXCLUDED.reason ELSE scrape_run.reason END")},
			{Column: clause.Column{Name: "finished_at"}, Value: gorm.Expr("COALESCE(EXCLUDED.finished_at, scrape_run.finished_at)")},
			{Column: clause.Column{Name: "updated_at"}, Value: gorm.Expr("EXCLUDED.updated_at")},
		},
	}).Omit("started_at", "last_event_at", "ended_at", "last_seq", "deduped", "workers", "expected", "expected_more", "expected_seq", "passes", "passes_started", "passes_ended", "events").Create(&runs).Error
	observe(start, "scrape_run", metrics_lib.DatabaseMetricMethodInsert, err)
	return err
}

func (r *ScrapeProgressRepository) StateCounts(ctx context.Context, names []string) ([]StateCount, error) {
	if len(names) == 0 {
		return nil, nil
	}
	start := time.Now()
	var out []StateCount
	err := r.db.DB.WithContext(ctx).Raw(`
		SELECT run_name, kind, state, count(*) AS n
		FROM scrape_run_item WHERE run_name IN ?
		GROUP BY run_name, kind, state`, names).Scan(&out).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	return out, err
}

func (r *ScrapeProgressRepository) Buckets(ctx context.Context, run string, startAt time.Time, stepSeconds int) ([]Bucket, error) {
	if stepSeconds < 1 {
		stepSeconds = 1
	}
	start := time.Now()
	var out []Bucket
	err := r.db.DB.WithContext(ctx).Raw(`
		SELECT b, sum(q) AS queued, sum(f) AS finished, sum(x) AS failed FROM (
			SELECT floor(extract(epoch FROM queued_at - ?) / ?)::int AS b, 1 AS q, 0 AS f, 0 AS x
			FROM scrape_run_item WHERE run_name = ?
			UNION ALL
			SELECT floor(extract(epoch FROM finished_at - ?) / ?)::int, 0, 1, CASE WHEN state = 'failed' THEN 1 ELSE 0 END
			FROM scrape_run_item
			WHERE run_name = ? AND finished_at IS NOT NULL AND state IN ('ok', 'partial', 'failed')
		) t GROUP BY b ORDER BY b`,
		startAt, stepSeconds, run, startAt, stepSeconds, run).Scan(&out).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	return out, err
}

func (r *ScrapeProgressRepository) WindowCounts(ctx context.Context, run string, since time.Time) (int, int, error) {
	start := time.Now()
	var row struct {
		Queued   int
		Finished int
	}
	err := r.db.DB.WithContext(ctx).Raw(`
		SELECT count(*) FILTER (WHERE queued_at > ?) AS queued,
		       count(*) FILTER (WHERE finished_at > ? AND state IN ('ok', 'partial', 'failed')) AS finished
		FROM scrape_run_item WHERE run_name = ?`, since, since, run).Scan(&row).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	return row.Queued, row.Finished, err
}

// below is true for d when d is somewhere under p. Paths are ids joined by
// '/', so d's path starts with p's path and a '/'. Written as a byte-wise
// range ('0' follows '/') so the text_pattern_ops index on path serves it.
func below(d, p string) string {
	return fmt.Sprintf("(%[1]s.run_name = %[2]s.run_name AND %[1]s.path ~>~ (%[2]s.path || '/') AND %[1]s.path ~<~ (%[2]s.path || '0'))", d, p)
}

// match is the filter as SQL on the alias a, with its arguments.
func match(a string, f ItemFilter) (string, []any) {
	var conds []string
	var args []any
	if f.Kind != "" {
		conds = append(conds, a+".kind = ?")
		args = append(args, f.Kind)
	}
	if len(f.States) > 0 {
		conds = append(conds, a+".state IN ?")
		args = append(args, f.States)
	}
	if f.Q != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(f.Q) + "%"
		conds = append(conds, "("+a+".label ILIKE ? OR "+a+".url ILIKE ?)")
		args = append(args, like, like)
	}
	if len(conds) == 0 {
		return "TRUE", nil
	}
	return "(" + strings.Join(conds, " AND ") + ")", args
}

const rankSQL = `CASE i.state WHEN 'failed' THEN 0 WHEN 'retrying' THEN 1 WHEN 'running' THEN 2 WHEN 'partial' THEN 3 WHEN 'queued' THEN 4 ELSE 5 END`

// Sorts are the orders ListItems knows. Each ends in i.id so pages are stable.
var Sorts = map[string]string{
	// Items with failures or retries in or below them first, then by their
	// own state, then in queue order.
	"problems": `(CASE WHEN i.state IN ('failed', 'retrying') THEN 1 ELSE 0 END + i.problems_below) DESC, ` + rankSQL + `, i.queue_seq, i.id`,
	"queue":    `CASE WHEN i.state = 'running' THEN 0 WHEN i.state IN ('queued', 'retrying') THEN 1 ELSE 2 END, i.queue_seq, i.id`,
	"recent":   `i.queued_at DESC, i.queue_seq DESC, i.id`,
	"az":       `lower(i.label), i.id`,
	// What is happening: running (latest started first), then retrying,
	// then finished (latest first), then the queue in queue order.
	"active": `CASE i.state WHEN 'running' THEN 0 WHEN 'retrying' THEN 1 WHEN 'queued' THEN 3 ELSE 2 END,
		(CASE WHEN i.state = 'running' THEN i.started_at END) DESC NULLS LAST,
		(CASE WHEN i.state IN ('ok', 'partial', 'failed') THEN i.finished_at END) DESC NULLS LAST,
		i.queue_seq, i.id`,
	// Latest finished first; what has not finished after, in queue order.
	"finished": `(CASE WHEN i.state IN ('ok', 'partial', 'failed') THEN i.finished_at END) DESC NULLS LAST, i.queue_seq, i.id`,
	"slowest":  `i.duration_ms DESC, i.queue_seq, i.id`,
}

// DefaultSort is the order of a query that names none.
const DefaultSort = "problems"

func orderBy(sort string) string {
	if o, ok := Sorts[sort]; ok {
		return o
	}
	return Sorts[DefaultSort]
}

const itemColumns = `i.run_name, i.id, i.kind, i.parent_id, i.path, i.depth, i.label, i.url, i.data, i.state,
	i.attempt, i.max_attempts, i.worker, i.queued_at, i.queue_seq, i.started_at, i.finished_at, i.duration_ms,
	i.error, i.error_class, i.warnings, i.attempts, i.last_seq, i.changed, i.children, i.problems_below`

func (r *ScrapeProgressRepository) ListItems(ctx context.Context, run string, q ItemQuery) (page *ItemPage, err error) {
	start := time.Now()
	defer func() { observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err) }()
	matchI, matchArgs := match("i", q.Filter)

	// with is a prefix the page and its count share; its arguments go first.
	with := ""
	var withArgs []any
	where := []string{"i.run_name = ?"}
	args := []any{run}
	if q.Parent != nil {
		if *q.Parent == "" {
			where = append(where, "i.parent_id IS NULL")
		} else {
			where = append(where, "i.parent_id = ?")
			args = append(args, *q.Parent)
		}
	}
	matches := matchI
	matchesArgs := matchArgs
	if q.Filter.Active() {
		if q.Parent != nil {
			// The matching items, and those with something matching below
			// them: the ancestors of every match, found in one pass over
			// the run rather than a look below every row.
			matchD, matchDArgs := match("d", q.Filter)
			with = `WITH m AS MATERIALIZED (
					SELECT d.id, d.path FROM scrape_run_item d WHERE d.run_name = ? AND ` + matchD + `
				), hit AS (
					SELECT id FROM m
					UNION SELECT a.id FROM m, unnest(string_to_array(m.path, '/')) AS a(id) WHERE a.id <> m.id
				) `
			withArgs = append([]any{run}, matchDArgs...)
			where = append(where, "i.id IN (SELECT id FROM hit)")
			matches, matchesArgs = "i.id IN (SELECT id FROM m)", nil
		} else {
			where = append(where, matchI)
			args = append(args, matchArgs...)
		}
	}
	limit := q.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := max(q.Offset, 0)
	cond := strings.Join(where, " AND ")

	tx := r.db.DB.WithContext(ctx)
	page = &ItemPage{}
	all := append(append(append([]any{}, withArgs...), matchesArgs...), args...)
	all = append(all, limit, offset)
	err = tx.Raw(with+`SELECT `+itemColumns+`, `+matches+` AS matches
		FROM scrape_run_item i WHERE `+cond+`
		ORDER BY `+orderBy(q.Sort)+`
		LIMIT ? OFFSET ?`, all...).Scan(&page.Rows).Error
	if err != nil {
		return nil, err
	}
	if len(page.Rows) < limit && (len(page.Rows) > 0 || offset == 0) {
		// The last page: the total needs no count.
		page.Total = offset + len(page.Rows)
	} else {
		var total int64
		countArgs := append(append([]any{}, withArgs...), args...)
		if err = tx.Raw(with+`SELECT count(*) FROM scrape_run_item i WHERE `+cond, countArgs...).Scan(&total).Error; err != nil {
			return nil, err
		}
		page.Total = int(total)
	}
	if err = r.queuePositions(tx, run, page.Rows); err != nil {
		return nil, err
	}
	return page, nil
}

// queuePositions sets QueuePosition on the queued and retrying rows: one
// count of the queue ahead of the first of them, then a walk of the queue
// from there to the last, both along the queue index -- never the whole
// queue unless the rows span it.
func (r *ScrapeProgressRepository) queuePositions(tx *gorm.DB, run string, rows []ItemRow) error {
	var waiting []*ItemRow
	for i := range rows {
		if rows[i].State == StateQueued || rows[i].State == StateRetrying {
			waiting = append(waiting, &rows[i])
		}
	}
	if len(waiting) == 0 {
		return nil
	}
	sort.Slice(waiting, func(a, b int) bool {
		if waiting[a].QueueSeq != waiting[b].QueueSeq {
			return waiting[a].QueueSeq < waiting[b].QueueSeq
		}
		return waiting[a].ID < waiting[b].ID
	})
	first, last := waiting[0], waiting[len(waiting)-1]
	ids := make([]string, len(waiting))
	for i, w := range waiting {
		ids[i] = w.ID
	}
	var found []struct {
		ID  string
		Pos int
	}
	err := tx.Raw(`
		WITH ahead AS (
			SELECT count(*) AS n FROM scrape_run_item
			WHERE run_name = ? AND state IN ('queued', 'retrying') AND (queue_seq, id) < (?, ?)
		)
		SELECT t.id, (SELECT n FROM ahead) + t.rn AS pos FROM (
			SELECT id, row_number() OVER (ORDER BY queue_seq, id) AS rn
			FROM scrape_run_item
			WHERE run_name = ? AND state IN ('queued', 'retrying')
				AND (queue_seq, id) >= (?, ?) AND (queue_seq, id) <= (?, ?)
		) t WHERE t.id IN ?`,
		run, first.QueueSeq, first.ID,
		run, first.QueueSeq, first.ID, last.QueueSeq, last.ID, ids).Scan(&found).Error
	if err != nil {
		return err
	}
	pos := make(map[string]int, len(found))
	for _, f := range found {
		pos[f.ID] = f.Pos
	}
	for _, w := range waiting {
		if p, ok := pos[w.ID]; ok {
			w.QueuePosition = &p
		}
	}
	return nil
}

func (r *ScrapeProgressRepository) ChildKinds(ctx context.Context, run, id string) (map[string]int, error) {
	start := time.Now()
	var rows []struct {
		Kind string
		N    int
	}
	err := r.db.DB.WithContext(ctx).Raw(`
		SELECT kind, count(*) AS n FROM scrape_run_item
		WHERE run_name = ? AND parent_id = ? GROUP BY kind`, run, id).Scan(&rows).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.Kind] = row.N
	}
	return out, nil
}

func (r *ScrapeProgressRepository) Subtrees(ctx context.Context, run string, ids []string, filter ItemFilter) (map[string]Subtree, error) {
	out := map[string]Subtree{}
	if len(ids) == 0 {
		return out, nil
	}
	start := time.Now()
	matchD, matchArgs := match("d", filter)
	var rows []struct {
		ID       string
		State    string
		N        int
		Matching int
	}
	args := append([]any{}, matchArgs...)
	args = append(args, run, ids)
	err := r.db.DB.WithContext(ctx).Raw(`
		SELECT p.id, d.state, count(*) AS n, count(*) FILTER (WHERE `+matchD+`) AS matching
		FROM scrape_run_item p
		CROSS JOIN LATERAL (
			SELECT d.kind, d.state, d.label, d.url FROM scrape_run_item d WHERE `+below("d", "p")+` OFFSET 0
		) d
		WHERE p.run_name = ? AND p.id IN ?
		GROUP BY p.id, d.state`, args...).Scan(&rows).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		s, ok := out[row.ID]
		if !ok {
			s = Subtree{ByState: map[string]int{}}
		}
		s.ByState[row.State] += row.N
		s.Matching += row.Matching
		out[row.ID] = s
	}
	return out, nil
}

func (r *ScrapeProgressRepository) GetItems(ctx context.Context, run string, ids []string) ([]ScrapeRunItem, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	start := time.Now()
	var items []ScrapeRunItem
	err := r.db.DB.WithContext(ctx).Where("run_name = ? AND id IN ?", run, ids).Find(&items).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	return items, err
}

func (r *ScrapeProgressRepository) ItemsSince(ctx context.Context, run string, cursor int64, limit int) (rows []ItemRow, err error) {
	start := time.Now()
	defer func() { observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err) }()
	tx := r.db.DB.WithContext(ctx)
	// An item not touched since changed was kept goes by its last_seq,
	// which was the run's cursor then.
	err = tx.Raw(`
		SELECT `+itemColumns+`, TRUE AS matches
		FROM scrape_run_item i
		WHERE i.run_name = ? AND (i.changed > ? OR (i.changed = 0 AND i.last_seq > ?))
		ORDER BY CASE WHEN i.changed > 0 THEN i.changed ELSE i.last_seq END, i.id LIMIT ?`, run, cursor, cursor, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, r.queuePositions(tx, run, rows)
}

func (r *ScrapeProgressRepository) FailedItems(ctx context.Context, run string, ids []string) ([]ScrapeRunItem, error) {
	start := time.Now()
	tx := r.db.DB.WithContext(ctx).Where("run_name = ? AND state = ?", run, StateFailed)
	if len(ids) > 0 {
		tx = tx.Where("id IN ?", ids)
	}
	var items []ScrapeRunItem
	err := tx.Order("queue_seq").Find(&items).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	return items, err
}

func (r *ScrapeProgressRepository) Prune(ctx context.Context, before time.Time) (int64, error) {
	start := time.Now()
	res := r.db.DB.WithContext(ctx).Where("updated_at < ?", before).Delete(&ScrapeRun{})
	observe(start, "scrape_run", metrics_lib.DatabaseMetricMethodDelete, res.Error)
	return res.RowsAffected, res.Error
}
