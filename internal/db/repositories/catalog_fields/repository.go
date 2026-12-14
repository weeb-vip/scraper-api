package catalog_fields

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/weeb-vip/scraper-api/internal/db"
	"gorm.io/gorm"
)

// CatalogFieldsRepositoryImpl is the catalog merge tables' storage. kind is
// "anime" or "work" throughout.
type CatalogFieldsRepositoryImpl interface {
	// Precedence is every field_precedence row.
	Precedence(ctx context.Context) ([]Precedence, error)
	// SavePrecedence sets the lists (field to sources) of kind in one
	// transaction, recording by; a list equal to the stored one is left as
	// it is. It returns the fields it changed, and ErrNotFound (writing
	// nothing) when a field has no row.
	SavePrecedence(ctx context.Context, kind string, lists map[string][]string, by string) ([]string, error)
	// ResetPrecedence sets a field's list back to its default_sources; it
	// reports whether that changed it. ErrNotFound when there is no row.
	ResetPrecedence(ctx context.Context, kind, field, by string) (bool, error)

	// Title is the title's merged columns; ErrNotFound when there is none.
	Title(ctx context.Context, kind, id string) (*Title, error)
	// Provenance is the title's field_provenance rows.
	Provenance(ctx context.Context, kind, id string) ([]Provenance, error)
	// SourceRecords is the stored record of every source id matched to the
	// title by a live (not retired) external_id, as the merger reads them.
	SourceRecords(ctx context.Context, kind, id string) ([]SourceRecord, error)
	// WorkBySourceID is our work for a source's live (not retired) id, or
	// nil: the merger's relation resolver.
	WorkBySourceID(ctx context.Context, source, sourceID string) (*TitleRef, error)
	// Search finds titles of kind by title, id or MAL id.
	Search(ctx context.Context, kind, query string, limit int) ([]TitleRef, error)

	// SetLock locks or unlocks a column, creating its provenance row (with
	// source) when there is none; an existing row keeps its source. by is
	// recorded as locked_by on a lock and cleared on an unlock.
	SetLock(ctx context.Context, kind, id, column, source string, locked bool, by string) error
	// UseValue sets the column to value and, in the same transaction,
	// records source as its provenance and locks it (locked_by by). A
	// plain UPDATE of the row, so CDC carries it like a merge's.
	UseValue(ctx context.Context, kind, id, column string, value any, source, by string) error
}

// CatalogFieldsRepository is the Postgres CatalogFieldsRepositoryImpl.
type CatalogFieldsRepository struct {
	db *db.DB
}

func NewCatalogFieldsRepository(database *db.DB) CatalogFieldsRepositoryImpl {
	return &CatalogFieldsRepository{db: database}
}

// tables is the table per kind.
var tables = map[string]string{"anime": "anime", "work": "work"}

// writable is the merged columns per kind: the only columns UseValue writes.
var writable = map[string]map[string]bool{
	"anime": set("title_romaji", "title_en", "title_jp", "synopsis", "start_date", "end_date",
		"status", "episodes", "duration", "image_url", "source_work_id"),
	"work": set("title_romaji", "title_en", "title_jp", "synopsis", "published_from", "published_to",
		"status", "chapters", "volumes", "image_url"),
}

func set(items ...string) map[string]bool {
	out := map[string]bool{}
	for _, s := range items {
		out[s] = true
	}
	return out
}

// titleSelect reads a title's merged columns under their field names.
var titleSelect = map[string]string{
	"anime": `SELECT id::text AS id, mal_id, type, title_romaji, title_en, title_jp AS title_native, synopsis,
		start_date, end_date, status, episodes, duration, NULL::int AS chapters, NULL::int AS volumes,
		image_url AS image, source_work_id::text AS source_work
		FROM anime WHERE id = ?`,
	"work": `SELECT id::text AS id, mal_id, type, title_romaji, title_en, title_jp AS title_native, synopsis,
		published_from AS start_date, published_to AS end_date, status, NULL::int AS episodes,
		NULL::text AS duration, chapters, volumes, image_url AS image, NULL::text AS source_work
		FROM work WHERE id = ?`,
}

type precedenceRow struct {
	MediaKind      string    `gorm:"column:media_kind"`
	Field          string    `gorm:"column:field"`
	Sources        string    `gorm:"column:sources"`
	DefaultSources string    `gorm:"column:default_sources"`
	UpdatedAt      time.Time `gorm:"column:updated_at"`
	UpdatedBy      string    `gorm:"column:updated_by"`
}

func (r *CatalogFieldsRepository) Precedence(ctx context.Context) ([]Precedence, error) {
	// Arrays as JSON: the pgx stdlib driver hands text[] over in its text
	// form, which JSON spares us parsing.
	var rows []precedenceRow
	err := r.db.DB.WithContext(ctx).Raw(`SELECT media_kind, field,
			array_to_json(sources)::text AS sources, array_to_json(default_sources)::text AS default_sources,
			updated_at, updated_by
		FROM field_precedence ORDER BY media_kind, field`).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]Precedence, 0, len(rows))
	for _, row := range rows {
		p := Precedence{MediaKind: row.MediaKind, Field: row.Field, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy}
		if err := json.Unmarshal([]byte(row.Sources), &p.Sources); err != nil {
			return nil, fmt.Errorf("field_precedence %s/%s sources: %w", row.MediaKind, row.Field, err)
		}
		if err := json.Unmarshal([]byte(row.DefaultSources), &p.DefaultSources); err != nil {
			return nil, fmt.Errorf("field_precedence %s/%s default_sources: %w", row.MediaKind, row.Field, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func (r *CatalogFieldsRepository) SavePrecedence(ctx context.Context, kind string, lists map[string][]string, by string) ([]string, error) {
	fields := make([]string, 0, len(lists))
	for f := range lists {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	var changed []string
	err := r.db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, f := range fields {
			list, err := json.Marshal(lists[f])
			if err != nil {
				return err
			}
			res := tx.Exec(`UPDATE field_precedence
				SET sources = ARRAY(SELECT json_array_elements_text(?::json)), updated_at = CURRENT_TIMESTAMP, updated_by = ?
				WHERE media_kind = ? AND field = ?
				  AND sources IS DISTINCT FROM ARRAY(SELECT json_array_elements_text(?::json))`,
				string(list), by, kind, f, string(list))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 1 {
				changed = append(changed, f)
				continue
			}
			var n int64
			if err := tx.Raw(`SELECT count(*) FROM field_precedence WHERE media_kind = ? AND field = ?`, kind, f).Scan(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("field_precedence %s/%s: %w", kind, f, ErrNotFound)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

func (r *CatalogFieldsRepository) ResetPrecedence(ctx context.Context, kind, field, by string) (bool, error) {
	res := r.db.DB.WithContext(ctx).Exec(`UPDATE field_precedence
		SET sources = default_sources, updated_at = CURRENT_TIMESTAMP, updated_by = ?
		WHERE media_kind = ? AND field = ? AND sources IS DISTINCT FROM default_sources`, by, kind, field)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 1 {
		return true, nil
	}
	var n int64
	if err := r.db.DB.WithContext(ctx).Raw(`SELECT count(*) FROM field_precedence WHERE media_kind = ? AND field = ?`, kind, field).Scan(&n).Error; err != nil {
		return false, err
	}
	if n == 0 {
		return false, fmt.Errorf("field_precedence %s/%s: %w", kind, field, ErrNotFound)
	}
	return false, nil
}

func (r *CatalogFieldsRepository) Title(ctx context.Context, kind, id string) (*Title, error) {
	q, ok := titleSelect[kind]
	if !ok {
		return nil, fmt.Errorf("kind %q: %w", kind, ErrNotFound)
	}
	var out []Title
	if err := r.db.DB.WithContext(ctx).Raw(q, id).Scan(&out).Error; err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s %s: %w", kind, id, ErrNotFound)
	}
	return &out[0], nil
}

func (r *CatalogFieldsRepository) Provenance(ctx context.Context, kind, id string) ([]Provenance, error) {
	var out []Provenance
	err := r.db.DB.WithContext(ctx).Raw(`SELECT field, source, locked, locked_by, updated_at
		FROM field_provenance WHERE media_kind = ? AND media_id = ? ORDER BY field`, kind, id).Scan(&out).Error
	return out, err
}

func (r *CatalogFieldsRepository) SourceRecords(ctx context.Context, kind, id string) ([]SourceRecord, error) {
	var out []SourceRecord
	err := r.db.DB.WithContext(ctx).Raw(`SELECT sr.source, sr.source_id, e.url, sr.record::text AS record, sr.fetched_at
		FROM source_record sr
		JOIN external_id e ON e.media_kind = sr.media_kind AND e.source = sr.source AND e.source_id = sr.source_id
		WHERE e.media_kind = ? AND e.media_id = ? AND e.retired_at IS NULL
		ORDER BY sr.source, sr.source_id`, kind, id).Scan(&out).Error
	return out, err
}

func (r *CatalogFieldsRepository) WorkBySourceID(ctx context.Context, source, sourceID string) (*TitleRef, error) {
	var out []TitleRef
	err := r.db.DB.WithContext(ctx).Raw(`SELECT w.id::text AS id, w.mal_id, w.type, w.title_en, w.title_romaji, w.title_jp AS title_native
		FROM external_id e JOIN work w ON w.id = e.media_id
		WHERE e.media_kind = 'work' AND e.source = ? AND e.source_id = ? AND e.retired_at IS NULL`, source, sourceID).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

// likePattern is a case-insensitive substring pattern for s, with LIKE's
// wildcards in s taken literally.
func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

func (r *CatalogFieldsRepository) Search(ctx context.Context, kind, query string, limit int) ([]TitleRef, error) {
	table, ok := tables[kind]
	if !ok {
		return nil, fmt.Errorf("kind %q: %w", kind, ErrNotFound)
	}
	like := likePattern(query)
	var out []TitleRef
	err := r.db.DB.WithContext(ctx).Raw(`SELECT id::text AS id, mal_id, type, title_en, title_romaji, title_jp AS title_native
		FROM `+table+`
		WHERE id::text = ? OR mal_id::text = ?
		   OR title_en ILIKE ? OR title_romaji ILIKE ? OR title_jp ILIKE ?
		ORDER BY coalesce(id::text = ? OR mal_id::text = ?, false) DESC,
		         (lower(coalesce(title_en, '')) = lower(?) OR lower(coalesce(title_romaji, '')) = lower(?)) DESC,
		         coalesce(nullif(title_en, ''), title_romaji, title_jp)
		LIMIT ?`,
		query, query, like, like, like, query, query, query, query, limit).Scan(&out).Error
	return out, err
}

func (r *CatalogFieldsRepository) SetLock(ctx context.Context, kind, id, column, source string, locked bool, by string) error {
	var lockedBy *string
	if locked && by != "" {
		lockedBy = &by
	}
	return r.db.DB.WithContext(ctx).Exec(`INSERT INTO field_provenance (media_kind, media_id, field, source, locked, locked_by)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (media_kind, media_id, field) DO UPDATE
		SET locked = EXCLUDED.locked, locked_by = EXCLUDED.locked_by, updated_at = CURRENT_TIMESTAMP`,
		kind, id, column, source, locked, lockedBy).Error
}

func (r *CatalogFieldsRepository) UseValue(ctx context.Context, kind, id, column string, value any, source, by string) error {
	table, ok := tables[kind]
	if !ok || !writable[kind][column] {
		return fmt.Errorf("%s.%s is not a merged column: %w", kind, column, ErrNotFound)
	}
	var lockedBy *string
	if by != "" {
		lockedBy = &by
	}
	return r.db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The row first, then its provenance: the merger's order, so the two
		// never wait on each other's locks.
		res := tx.Exec(`UPDATE "`+table+`" SET "`+column+`" = ?, "updated_at" = CURRENT_TIMESTAMP WHERE id = ?`, value, id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("%s %s: %w", kind, id, ErrNotFound)
		}
		return tx.Exec(`INSERT INTO field_provenance (media_kind, media_id, field, source, locked, locked_by)
			VALUES (?, ?, ?, ?, true, ?)
			ON CONFLICT (media_kind, media_id, field) DO UPDATE
			SET source = EXCLUDED.source, locked = true, locked_by = EXCLUDED.locked_by, updated_at = CURRENT_TIMESTAMP`,
			kind, id, column, source, lockedBy).Error
	})
}
