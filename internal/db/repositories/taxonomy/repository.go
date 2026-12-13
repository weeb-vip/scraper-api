package taxonomy

import (
	"context"
	"errors"
	"strings"
	"time"

	metrics_lib "github.com/TempMee/go-metrics-lib"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/weeb-vip/scraper-api/internal/db"
	"github.com/weeb-vip/scraper-api/metrics"
	"gorm.io/gorm"
)

var (
	// ErrNotFound: no such tag or alias.
	ErrNotFound = errors.New("not found")
	// ErrSlugTaken: a tag with that slug exists.
	ErrSlugTaken = errors.New("slug taken")
)

// TaxonomyRepositoryImpl is the tag taxonomy's storage.
type TaxonomyRepositoryImpl interface {
	ListTags(ctx context.Context, f TagFilter) ([]Tag, int, error)
	// GetTag returns ErrNotFound when no tag has the slug.
	GetTag(ctx context.Context, slug string) (*Tag, error)
	// Ancestors returns the ids above tag id, its parent first. It stops at
	// a cycle rather than looping.
	Ancestors(ctx context.Context, id int64) ([]int64, error)
	// UpdateTag writes w over tag id, including its slug.
	UpdateTag(ctx context.Context, id int64, w TagWrite) error
	// Aliases returns the aliases pointing at tag id, by source and key.
	Aliases(ctx context.Context, tagID int64) ([]Alias, error)
	// GetAlias returns ErrNotFound when the source tag has no alias.
	GetAlias(ctx context.Context, source, key string) (*Alias, error)
	ListUnmapped(ctx context.Context, f UnmappedFilter) ([]Unmapped, int, error)
	UnmappedSources(ctx context.Context) ([]string, error)
	// SaveAlias, in one transaction: creates w.NewTag if set (ErrSlugTaken
	// when the slug is in use), writes the alias, takes the source tag off
	// the review queue, and calls retag_source_key for it.
	SaveAlias(ctx context.Context, w AliasWrite) (*AliasResult, error)
}

// TaxonomyRepository is the Postgres TaxonomyRepositoryImpl.
type TaxonomyRepository struct {
	db *db.DB
}

func NewTaxonomyRepository(database *db.DB) TaxonomyRepositoryImpl {
	return &TaxonomyRepository{db: database}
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

// likePattern is a case-insensitive substring pattern for s, with LIKE's
// wildcards in s taken literally.
func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

const tagColumns = `
	t.id, t.slug, t.name, t.category, t.description, t.is_adult, t.parent_id,
	p.slug AS parent_slug, t.created_at, t.updated_at,
	(SELECT count(*) FROM tag_alias a WHERE a.tag_id = t.id) AS alias_count,
	(SELECT count(*) FROM media_tag m WHERE m.tag_id = t.id) AS title_count`

func (r *TaxonomyRepository) ListTags(ctx context.Context, f TagFilter) (tags []Tag, total int, err error) {
	defer func(start time.Time) { observe(start, "tag", metrics_lib.DatabaseMetricMethodSelect, err) }(time.Now())

	where := `WHERE (? = '' OR t.category = ?) AND (? = '' OR t.slug ILIKE ? OR t.name ILIKE ?)`
	search := strings.TrimSpace(f.Search)
	pattern := likePattern(search)
	args := []interface{}{f.Category, f.Category, search, pattern, pattern}

	var count int64
	if err = r.db.DB.WithContext(ctx).Raw(`SELECT count(*) FROM tag t `+where, args...).Scan(&count).Error; err != nil {
		return nil, 0, err
	}
	err = r.db.DB.WithContext(ctx).Raw(`SELECT `+tagColumns+` FROM tag t LEFT JOIN tag p ON p.id = t.parent_id `+where+`
		ORDER BY t.category, lower(t.name), t.id LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...).Scan(&tags).Error
	return tags, int(count), err
}

func (r *TaxonomyRepository) GetTag(ctx context.Context, slug string) (tag *Tag, err error) {
	defer func(start time.Time) { observe(start, "tag", metrics_lib.DatabaseMetricMethodSelect, err) }(time.Now())

	var tags []Tag
	err = r.db.DB.WithContext(ctx).Raw(`SELECT `+tagColumns+` FROM tag t LEFT JOIN tag p ON p.id = t.parent_id
		WHERE t.slug = ?`, slug).Scan(&tags).Error
	if err != nil {
		return nil, err
	}
	if len(tags) == 0 {
		return nil, ErrNotFound
	}
	return &tags[0], nil
}

func (r *TaxonomyRepository) Ancestors(ctx context.Context, id int64) (ids []int64, err error) {
	defer func(start time.Time) { observe(start, "tag", metrics_lib.DatabaseMetricMethodSelect, err) }(time.Now())

	// UNION, not UNION ALL: a row seen before ends the walk, so a cycle
	// already in the table cannot loop it.
	err = r.db.DB.WithContext(ctx).Raw(`
		WITH RECURSIVE up(id, depth) AS (
			SELECT parent_id, 1 FROM tag WHERE id = ? AND parent_id IS NOT NULL
			UNION
			SELECT t.parent_id, up.depth + 1 FROM tag t JOIN up ON t.id = up.id
			WHERE t.parent_id IS NOT NULL AND up.depth < 100
		)
		SELECT id FROM up GROUP BY id ORDER BY min(depth)`, id).Scan(&ids).Error
	return ids, err
}

func (r *TaxonomyRepository) UpdateTag(ctx context.Context, id int64, w TagWrite) (err error) {
	defer func(start time.Time) { observe(start, "tag", metrics_lib.DatabaseMetricMethodUpdate, err) }(time.Now())

	res := r.db.DB.WithContext(ctx).Exec(`UPDATE tag SET slug = ?, name = ?, category = ?, description = ?,
		is_adult = ?, parent_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		w.Slug, w.Name, w.Category, w.Description, w.IsAdult, w.ParentID, id)
	if res.Error != nil {
		if isUniqueViolation(res.Error) {
			return ErrSlugTaken
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

const aliasColumns = `
	a.source, a.source_key, a.tag_id, t.slug AS tag_slug, a.ignored, a.created_by,
	a.created_at, a.updated_at,
	(SELECT count(*) FROM media_source_tag s WHERE s.source = a.source AND s.source_key = a.source_key) AS title_count`

func (r *TaxonomyRepository) Aliases(ctx context.Context, tagID int64) (aliases []Alias, err error) {
	defer func(start time.Time) { observe(start, "tag_alias", metrics_lib.DatabaseMetricMethodSelect, err) }(time.Now())

	err = r.db.DB.WithContext(ctx).Raw(`SELECT `+aliasColumns+` FROM tag_alias a LEFT JOIN tag t ON t.id = a.tag_id
		WHERE a.tag_id = ? ORDER BY a.source, a.source_key`, tagID).Scan(&aliases).Error
	return aliases, err
}

func (r *TaxonomyRepository) GetAlias(ctx context.Context, source, key string) (alias *Alias, err error) {
	defer func(start time.Time) { observe(start, "tag_alias", metrics_lib.DatabaseMetricMethodSelect, err) }(time.Now())

	var aliases []Alias
	err = r.db.DB.WithContext(ctx).Raw(`SELECT `+aliasColumns+` FROM tag_alias a LEFT JOIN tag t ON t.id = a.tag_id
		WHERE a.source = ? AND a.source_key = ?`, source, key).Scan(&aliases).Error
	if err != nil {
		return nil, err
	}
	if len(aliases) == 0 {
		return nil, ErrNotFound
	}
	return &aliases[0], nil
}

func (r *TaxonomyRepository) ListUnmapped(ctx context.Context, f UnmappedFilter) (rows []Unmapped, total int, err error) {
	defer func(start time.Time) { observe(start, "unmapped_tag", metrics_lib.DatabaseMetricMethodSelect, err) }(time.Now())

	where := `WHERE (? = '' OR u.source = ?) AND (? = '' OR u.name ILIKE ? OR u.source_key ILIKE ?)`
	search := strings.TrimSpace(f.Search)
	pattern := likePattern(search)
	args := []interface{}{f.Source, f.Source, search, pattern, pattern}

	var count int64
	if err = r.db.DB.WithContext(ctx).Raw(`SELECT count(*) FROM unmapped_tag u `+where, args...).Scan(&count).Error; err != nil {
		return nil, 0, err
	}
	// The example's title the way the catalogue shows it: English, else
	// romaji, else Japanese.
	err = r.db.DB.WithContext(ctx).Raw(`SELECT u.source, u.source_key, u.name, u.first_seen, u.last_seen,
			u.seen_count, u.example_media_kind, u.example_media_id::text AS example_media_id,
			CASE u.example_media_kind
				WHEN 'anime' THEN (SELECT coalesce(nullif(an.title_en, ''), nullif(an.title_romaji, ''), an.title_jp)
					FROM anime an WHERE an.id = u.example_media_id)
				WHEN 'work' THEN (SELECT coalesce(nullif(w.title_en, ''), nullif(w.title_romaji, ''), w.title_jp)
					FROM work w WHERE w.id = u.example_media_id)
			END AS example_title
		FROM unmapped_tag u `+where+`
		ORDER BY u.seen_count DESC, u.last_seen DESC, u.source, u.source_key
		LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...).Scan(&rows).Error
	return rows, int(count), err
}

func (r *TaxonomyRepository) UnmappedSources(ctx context.Context) (sources []string, err error) {
	defer func(start time.Time) { observe(start, "unmapped_tag", metrics_lib.DatabaseMetricMethodSelect, err) }(time.Now())

	err = r.db.DB.WithContext(ctx).Raw(`SELECT DISTINCT source FROM unmapped_tag ORDER BY source`).Scan(&sources).Error
	return sources, err
}

func (r *TaxonomyRepository) SaveAlias(ctx context.Context, w AliasWrite) (result *AliasResult, err error) {
	defer func(start time.Time) { observe(start, "tag_alias", metrics_lib.DatabaseMetricMethodInsert, err) }(time.Now())

	result = &AliasResult{TagID: w.TagID}
	if w.Ignored {
		result.TagID = nil
	}
	err = r.db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if w.NewTag != nil {
			t := w.NewTag
			var id int64
			if err := tx.Raw(`INSERT INTO tag (slug, name, category, description, is_adult, parent_id)
				VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
				t.Slug, t.Name, t.Category, t.Description, t.IsAdult, t.ParentID).Row().Scan(&id); err != nil {
				if isUniqueViolation(err) {
					return ErrSlugTaken
				}
				return err
			}
			result.TagID = &id
		}

		if err := tx.Exec(`INSERT INTO tag_alias (source, source_key, tag_id, ignored, created_by)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (source, source_key) DO UPDATE SET tag_id = EXCLUDED.tag_id,
				ignored = EXCLUDED.ignored, created_by = EXCLUDED.created_by, updated_at = CURRENT_TIMESTAMP`,
			w.Source, w.SourceKey, result.TagID, w.Ignored, w.CreatedBy).Error; err != nil {
			return err
		}
		if err := tx.Exec(`DELETE FROM unmapped_tag WHERE source = ? AND source_key = ?`,
			w.Source, w.SourceKey).Error; err != nil {
			return err
		}
		return tx.Raw(`SELECT retag_source_key(?, ?)`, w.Source, w.SourceKey).Row().Scan(&result.Retagged)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
