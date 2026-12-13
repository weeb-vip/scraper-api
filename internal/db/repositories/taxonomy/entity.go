// Package taxonomy reads and writes the tag taxonomy in the anime database:
// tag, tag_alias, unmapped_tag, with counts from media_tag and
// media_source_tag. The tables belong to anime-scraper-go (migration
// 1797177600000_catalog_taxonomy_and_sources); so do the retag_source_key
// and retag_all functions that re-derive media_tag.
package taxonomy

import "time"

// Tag is a row of tag with its parent's slug and its counts.
type Tag struct {
	ID          int64     `gorm:"column:id"`
	Slug        string    `gorm:"column:slug"`
	Name        string    `gorm:"column:name"`
	Category    string    `gorm:"column:category"`
	Description *string   `gorm:"column:description"`
	IsAdult     bool      `gorm:"column:is_adult"`
	ParentID    *int64    `gorm:"column:parent_id"`
	ParentSlug  *string   `gorm:"column:parent_slug"`
	AliasCount  int       `gorm:"column:alias_count"`
	TitleCount  int       `gorm:"column:title_count"`
	CreatedAt   time.Time `gorm:"column:created_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at"`
}

// Alias is a row of tag_alias with its tag's slug and the number of titles
// the source gives that tag.
type Alias struct {
	Source     string    `gorm:"column:source"`
	SourceKey  string    `gorm:"column:source_key"`
	TagID      *int64    `gorm:"column:tag_id"`
	TagSlug    *string   `gorm:"column:tag_slug"`
	Ignored    bool      `gorm:"column:ignored"`
	CreatedBy  string    `gorm:"column:created_by"`
	TitleCount int       `gorm:"column:title_count"`
	CreatedAt  time.Time `gorm:"column:created_at"`
	UpdatedAt  time.Time `gorm:"column:updated_at"`
}

// Unmapped is a review-queue row with its example title's name.
type Unmapped struct {
	Source       string    `gorm:"column:source"`
	SourceKey    string    `gorm:"column:source_key"`
	Name         string    `gorm:"column:name"`
	FirstSeen    time.Time `gorm:"column:first_seen"`
	LastSeen     time.Time `gorm:"column:last_seen"`
	SeenCount    int       `gorm:"column:seen_count"`
	ExampleKind  *string   `gorm:"column:example_media_kind"`
	ExampleID    *string   `gorm:"column:example_media_id"`
	ExampleTitle *string   `gorm:"column:example_title"`
}

// TagFilter selects tags. Empty strings match everything.
type TagFilter struct {
	Search   string
	Category string
	Limit    int
	Offset   int
}

// UnmappedFilter selects review-queue rows. Empty strings match everything.
type UnmappedFilter struct {
	Source string
	Search string
	Limit  int
	Offset int
}

// TagWrite is a tag's editable columns.
type TagWrite struct {
	Slug        string
	Name        string
	Category    string
	Description *string
	IsAdult     bool
	ParentID    *int64
}

// AliasWrite points Source/SourceKey at TagID, or ignores it. When NewTag is
// set the tag is created first and TagID is ignored.
type AliasWrite struct {
	Source    string
	SourceKey string
	TagID     *int64
	Ignored   bool
	CreatedBy string
	NewTag    *TagWrite
}

// AliasResult is what SaveAlias did.
type AliasResult struct {
	// TagID is the tag the alias now points at (the new one, with NewTag);
	// nil when ignored.
	TagID *int64
	// Retagged is retag_source_key's answer: titles re-derived.
	Retagged int
}
