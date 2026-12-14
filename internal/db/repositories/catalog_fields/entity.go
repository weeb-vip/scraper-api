// Package catalog_fields reads and writes the multi-source catalog's merge
// tables in the anime database, which anime-scraper-go owns (migrations
// 1797177600000_catalog_taxonomy_and_sources and
// 1797177600005_field_precedence):
//
//   - field_precedence: the source order per kind ("anime", "work") and merge
//     field, with precedence.go's list in default_sources;
//   - field_provenance: per title and column, the source that supplied the
//     value, whether an admin locked it, and who;
//   - source_record: each source's last answer for a title, reached through
//     a live (not retired) external_id row;
//   - the merged columns of anime and work.
//
// Writes follow the merger's semantics: a column an admin sets is locked in
// field_provenance in the same transaction, so no merge overwrites it.
package catalog_fields

import (
	"errors"
	"time"
)

// ErrNotFound: no such title, or no field_precedence row for a field.
var ErrNotFound = errors.New("not found")

// Precedence is a row of field_precedence. Field is the merge field's name
// (title_native, start_date...), not a column.
type Precedence struct {
	MediaKind      string
	Field          string
	Sources        []string
	DefaultSources []string
	UpdatedAt      time.Time
	UpdatedBy      string
}

// Title is a title's merged columns under their field names (anime.title_jp
// is TitleNative, work.published_from is StartDate). Columns a kind does not
// have are nil.
type Title struct {
	ID          string     `gorm:"column:id"`
	MalID       *int       `gorm:"column:mal_id"`
	Type        *string    `gorm:"column:type"`
	TitleRomaji *string    `gorm:"column:title_romaji"`
	TitleEn     *string    `gorm:"column:title_en"`
	TitleNative *string    `gorm:"column:title_native"`
	Synopsis    *string    `gorm:"column:synopsis"`
	StartDate   *time.Time `gorm:"column:start_date"`
	EndDate     *time.Time `gorm:"column:end_date"`
	Status      *string    `gorm:"column:status"`
	Episodes    *int       `gorm:"column:episodes"`
	Duration    *string    `gorm:"column:duration"`
	Chapters    *int       `gorm:"column:chapters"`
	Volumes     *int       `gorm:"column:volumes"`
	Image       *string    `gorm:"column:image"`
	SourceWork  *string    `gorm:"column:source_work"`
}

// Provenance is a row of field_provenance. Field is the column name.
type Provenance struct {
	Field     string    `gorm:"column:field"`
	Source    string    `gorm:"column:source"`
	Locked    bool      `gorm:"column:locked"`
	LockedBy  *string   `gorm:"column:locked_by"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// SourceRecord is a source's stored record of a title, with its external_id.
type SourceRecord struct {
	Source    string    `gorm:"column:source"`
	SourceID  string    `gorm:"column:source_id"`
	URL       *string   `gorm:"column:url"`
	Record    string    `gorm:"column:record"`
	FetchedAt time.Time `gorm:"column:fetched_at"`
}

// TitleRef is a title found by search or by a source's id.
type TitleRef struct {
	ID          string  `gorm:"column:id" json:"id"`
	MalID       *int    `gorm:"column:mal_id" json:"malId,omitempty"`
	Type        *string `gorm:"column:type" json:"type,omitempty"`
	TitleEn     *string `gorm:"column:title_en" json:"titleEn,omitempty"`
	TitleRomaji *string `gorm:"column:title_romaji" json:"titleRomaji,omitempty"`
	TitleNative *string `gorm:"column:title_native" json:"titleNative,omitempty"`
}
