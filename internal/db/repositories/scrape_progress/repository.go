package scrape_progress

import (
	"context"
	"errors"
	"fmt"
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
	// replicas folding the same run take turns.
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
	ListItems(ctx context.Context, run string, q ItemQuery) ([]ItemRow, error)
	Subtrees(ctx context.Context, run string, ids []string, filter ItemFilter) (map[string]Subtree, error)
	GetItems(ctx context.Context, run string, ids []string) ([]ScrapeRunItem, error)
	// ItemsSince returns items changed by events after seq, oldest change first.
	ItemsSince(ctx context.Context, run string, seq int64, limit int) ([]ItemRow, error)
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

func (r *ScrapeProgressRepository) Fold(ctx context.Context, runName string, itemIDs []string, fn FoldFunc) (err error) {
	start := time.Now()
	defer func() { observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodUpdate, err) }()

	return r.db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&ScrapeRun{Name: runName, CreatedAt: time.Now(), UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		var run ScrapeRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("name = ?", runName).First(&run).Error; err != nil {
			return err
		}
		items := map[string]*ScrapeRunItem{}
		if len(itemIDs) > 0 {
			var rows []ScrapeRunItem
			if err := tx.Where("run_name = ? AND id IN ?", runName, itemIDs).Find(&rows).Error; err != nil {
				return err
			}
			for i := range rows {
				items[rows[i].ID] = &rows[i]
			}
		}
		changed, err := fn(&run, items)
		if err != nil {
			return err
		}
		run.UpdatedAt = time.Now()
		if err := tx.Save(&run).Error; err != nil {
			return err
		}
		for i := 0; i < len(changed); i += saveBatch {
			end := min(i+saveBatch, len(changed))
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(changed[i:end]).Error; err != nil {
				return err
			}
		}
		return nil
	})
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
			{Column: clause.Column{Name: "command"}, Value: gorm.Expr("CASE WHEN EXCLUDED.command <> '' THEN EXCLUDED.command ELSE scrape_run.command END")},
			{Column: clause.Column{Name: "created_at"}, Value: gorm.Expr("EXCLUDED.created_at")},
			{Column: clause.Column{Name: "pod"}, Value: gorm.Expr("CASE WHEN EXCLUDED.pod <> '' THEN EXCLUDED.pod ELSE scrape_run.pod END")},
			{Column: clause.Column{Name: "status"}, Value: gorm.Expr("CASE WHEN EXCLUDED.status <> '' THEN EXCLUDED.status ELSE scrape_run.status END")},
			{Column: clause.Column{Name: "reason"}, Value: gorm.Expr("CASE WHEN EXCLUDED.status <> '' THEN EXCLUDED.reason ELSE scrape_run.reason END")},
			{Column: clause.Column{Name: "finished_at"}, Value: gorm.Expr("COALESCE(EXCLUDED.finished_at, scrape_run.finished_at)")},
			{Column: clause.Column{Name: "updated_at"}, Value: gorm.Expr("EXCLUDED.updated_at")},
		},
	}).Omit("started_at", "last_event_at", "ended_at", "last_seq", "deduped", "workers").Create(&runs).Error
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

func orderBy(sort string) string {
	switch sort {
	case "queue":
		return `CASE WHEN i.state = 'running' THEN 0 WHEN i.state IN ('queued', 'retrying') THEN 1 ELSE 2 END, i.queue_seq, i.id`
	case "recent":
		return `i.queued_at DESC, i.queue_seq DESC, i.id`
	case "az":
		return `lower(i.label), i.id`
	default:
		// Items with failures or retries below them first, then by their own
		// state, then in queue order.
		return `(CASE WHEN i.state IN ('failed', 'retrying') THEN 1 ELSE 0 END
			+ (SELECT count(*) FROM scrape_run_item d WHERE ` + below("d", "i") + ` AND d.state IN ('failed', 'retrying'))) DESC,
			` + rankSQL + `, i.queue_seq, i.id`
	}
}

const itemColumns = `i.run_name, i.id, i.kind, i.parent_id, i.path, i.depth, i.label, i.url, i.data, i.state,
	i.attempt, i.max_attempts, i.worker, i.queued_at, i.queue_seq, i.started_at, i.finished_at, i.duration_ms,
	i.error, i.error_class, i.warnings, i.attempts, i.last_seq`

func (r *ScrapeProgressRepository) ListItems(ctx context.Context, run string, q ItemQuery) ([]ItemRow, error) {
	start := time.Now()
	matchI, matchArgs := match("i", q.Filter)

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
	if q.Filter.Active() {
		if q.Parent != nil {
			matchD, matchDArgs := match("d", q.Filter)
			where = append(where, "("+matchI+" OR EXISTS (SELECT 1 FROM scrape_run_item d WHERE "+below("d", "i")+" AND "+matchD+"))")
			args = append(args, matchArgs...)
			args = append(args, matchDArgs...)
		} else {
			where = append(where, matchI)
			args = append(args, matchArgs...)
		}
	}
	limit := q.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}

	sql := `
		WITH q AS (
			SELECT id, row_number() OVER (ORDER BY queue_seq, id) AS pos
			FROM scrape_run_item WHERE run_name = ? AND state IN ('queued', 'retrying')
		)
		SELECT ` + itemColumns + `,
			q.pos AS queue_position,
			(SELECT count(*) FROM scrape_run_item c WHERE c.run_name = i.run_name AND c.parent_id = i.id) AS children,
			` + matchI + ` AS matches,
			count(*) OVER () AS total
		FROM scrape_run_item i LEFT JOIN q ON q.id = i.id
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY ` + orderBy(q.Sort) + `
		LIMIT ? OFFSET ?`
	all := append([]any{run}, matchArgs...)
	all = append(all, args...)
	all = append(all, limit, max(q.Offset, 0))

	var rows []ItemRow
	err := r.db.DB.WithContext(ctx).Raw(sql, all...).Scan(&rows).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	return rows, err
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
		FROM scrape_run_item p JOIN scrape_run_item d ON `+below("d", "p")+`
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

func (r *ScrapeProgressRepository) ItemsSince(ctx context.Context, run string, seq int64, limit int) ([]ItemRow, error) {
	start := time.Now()
	var rows []ItemRow
	err := r.db.DB.WithContext(ctx).Raw(`
		WITH q AS (
			SELECT id, row_number() OVER (ORDER BY queue_seq, id) AS pos
			FROM scrape_run_item WHERE run_name = ? AND state IN ('queued', 'retrying')
		)
		SELECT `+itemColumns+`, q.pos AS queue_position,
			(SELECT count(*) FROM scrape_run_item c WHERE c.run_name = i.run_name AND c.parent_id = i.id) AS children,
			TRUE AS matches, 0 AS total
		FROM scrape_run_item i LEFT JOIN q ON q.id = i.id
		WHERE i.run_name = ? AND i.last_seq > ?
		ORDER BY i.last_seq LIMIT ?`, run, run, seq, limit).Scan(&rows).Error
	observe(start, "scrape_run_item", metrics_lib.DatabaseMetricMethodSelect, err)
	return rows, err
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
