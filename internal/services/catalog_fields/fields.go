package catalog_fields

import (
	"time"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/catalog_fields"
)

// What follows mirrors anime-scraper-go's internal/catalog (fields.go,
// precedence.go, RecordValues in fields.go): the merged fields, their
// columns, the sources a list may name, StaleAfter and the nominal image
// widths. anime-scraper-go owns the merge; change the two together.

// StaleAfter is how old a source's record gets before the merger moves the
// source to the end of every list.
const StaleAfter = 90 * 24 * time.Hour

// Kinds are the media kinds, as field_precedence and field_provenance name
// them.
var Kinds = []string{"anime", "work"}

// FieldDef is one merged field of a kind.
type FieldDef struct {
	// Field is the merge field's name (field_precedence.field).
	Field string `json:"field"`
	// Column is the column it lands in (field_provenance.field).
	Column string `json:"column"`
	Label  string `json:"label"`
	// Type is how the panel shows the value: text, longtext, date, number,
	// image or work.
	Type string `json:"type"`
	// Resolution is set for the image, which has no list: the highest
	// resolution any source has wins.
	Resolution bool `json:"resolution,omitempty"`
}

// fields is the merge order per kind (catalog.Fields).
var fields = map[string][]FieldDef{
	"anime": {
		{Field: "title_romaji", Column: "title_romaji", Label: "Romaji title", Type: "text"},
		{Field: "title_en", Column: "title_en", Label: "English title", Type: "text"},
		{Field: "title_native", Column: "title_jp", Label: "Native title", Type: "text"},
		{Field: "synopsis", Column: "synopsis", Label: "Synopsis", Type: "longtext"},
		{Field: "start_date", Column: "start_date", Label: "Start date", Type: "date"},
		{Field: "end_date", Column: "end_date", Label: "End date", Type: "date"},
		{Field: "status", Column: "status", Label: "Status", Type: "text"},
		{Field: "episodes", Column: "episodes", Label: "Episodes", Type: "number"},
		{Field: "duration", Column: "duration", Label: "Duration", Type: "text"},
		{Field: "image", Column: "image_url", Label: "Cover image", Type: "image", Resolution: true},
		{Field: "source_work", Column: "source_work_id", Label: "Source work", Type: "work"},
	},
	"work": {
		{Field: "title_romaji", Column: "title_romaji", Label: "Romaji title", Type: "text"},
		{Field: "title_en", Column: "title_en", Label: "English title", Type: "text"},
		{Field: "title_native", Column: "title_jp", Label: "Native title", Type: "text"},
		{Field: "synopsis", Column: "synopsis", Label: "Synopsis", Type: "longtext"},
		{Field: "start_date", Column: "published_from", Label: "Published from", Type: "date"},
		{Field: "end_date", Column: "published_to", Label: "Published to", Type: "date"},
		{Field: "status", Column: "status", Label: "Status", Type: "text"},
		{Field: "chapters", Column: "chapters", Label: "Chapters", Type: "number"},
		{Field: "volumes", Column: "volumes", Label: "Volumes", Type: "number"},
		{Field: "image", Column: "image_url", Label: "Cover image", Type: "image", Resolution: true},
	},
}

// Fields is kind's merged fields, in merge order.
func Fields(kind string) []FieldDef { return fields[kind] }

// fieldDef is kind's field named f (by field name or column), or nil.
func fieldDef(kind, f string) *FieldDef {
	for i, d := range fields[kind] {
		if d.Field == f || d.Column == f {
			return &fields[kind][i]
		}
	}
	return nil
}

// SourceDef is a source a precedence list may name.
type SourceDef struct {
	Source string `json:"source"`
	Label  string `json:"label"`
}

// sources per kind (catalog.KnownSources).
var sources = map[string][]SourceDef{
	"anime": {{"anilist", "AniList"}, {"myanimelist", "MyAnimeList"}, {"kitsu", "Kitsu"}},
	"work": {{"anilist", "AniList"}, {"myanimelist", "MyAnimeList"}, {"kitsu", "Kitsu"},
		{"mangaupdates", "MangaUpdates"}, {"mangadex", "MangaDex"}},
}

// Sources is the sources kind's lists may name.
func Sources(kind string) []SourceDef { return sources[kind] }

func knownSource(kind, s string) bool {
	for _, d := range sources[kind] {
		if d.Source == s {
			return true
		}
	}
	return false
}

// nominalImageWidth is the width a source's picture is taken to have when
// its record does not say.
var nominalImageWidth = map[string]int{"myanimelist": 225, "anilist": 230}

// rowSource is who the merger takes a column with no provenance row to come
// from: everything stored before the catalog existed was scraped from MAL.
const rowSource = "myanimelist"

// currentValues are a title's columns as field values.
func currentValues(kind string, t *repo.Title) map[string]value {
	out := map[string]value{}
	putString := func(f string, s *string) {
		if s != nil && *s != "" {
			out[f] = value{raw: *s}
		}
	}
	putInt := func(f string, n *int) {
		if n != nil && *n != 0 {
			out[f] = value{raw: *n}
		}
	}
	putTime := func(f string, at *time.Time) {
		if at != nil && !at.IsZero() {
			out[f] = value{raw: at.UTC()}
		}
	}
	putString("title_romaji", t.TitleRomaji)
	putString("title_en", t.TitleEn)
	putString("title_native", t.TitleNative)
	putString("synopsis", t.Synopsis)
	putTime("start_date", t.StartDate)
	putTime("end_date", t.EndDate)
	putString("status", t.Status)
	if kind == "anime" {
		putInt("episodes", t.Episodes)
		putString("duration", t.Duration)
		putString("source_work", t.SourceWork)
	} else {
		putInt("chapters", t.Chapters)
		putInt("volumes", t.Volumes)
	}
	if t.Image != nil && *t.Image != "" {
		out["image"] = value{raw: *t.Image}
	}
	return out
}
