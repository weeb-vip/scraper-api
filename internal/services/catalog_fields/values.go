package catalog_fields

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/catalog_fields"
	"strings"
	"time"
)

// record is the part of anime-scraper-go's catalog.Record (source_record.record)
// the merged fields come from.
type record struct {
	Ref struct {
		Kind, Source, SourceID string
	}
	URL    string
	Titles []struct {
		Lang string
		Text string
	}
	Synopsis    *string
	Format      *string
	Status      *string
	StartDate   *date
	EndDate     *date
	Episodes    *int
	DurationMin *int
	Chapters    *int
	Volumes     *int
	ImageURL    *string
	ImageWidth  *int
	Relations   []struct {
		Type string
		Ref  struct {
			Kind, Source, SourceID string
		}
	}
}

type date struct{ Year, Month, Day int }

// partialDate is a date known to the month only.
type partialDate struct{ Year, Month int }

func (p partialDate) time() time.Time {
	return time.Date(p.Year, time.Month(p.Month), 1, 0, 0, 0, 0, time.UTC)
}

// value is one field's value: string, int, time.Time or partialDate; width
// for an image.
type value struct {
	raw   any
	width int
}

// column is what is written to the column (a month-only date is the first
// of the month, as the merger writes it).
func (v value) column() any {
	if p, ok := v.raw.(partialDate); ok {
		return p.time()
	}
	return v.raw
}

func (v value) partial() bool {
	_, ok := v.raw.(partialDate)
	return ok
}

// Value is a field value as the panel shows it.
type Value struct {
	// Value is the JSON value: a string, a number, or a date as
	// "2009-04-05" ("2009-04" when known to the month only).
	Value   any    `json:"value"`
	Display string `json:"display"`
	Partial bool   `json:"partial,omitempty"`
	// Width is an image's width in pixels, when known.
	Width int `json:"width,omitempty"`
}

func (v value) view() *Value {
	out := &Value{Width: v.width}
	switch x := v.raw.(type) {
	case time.Time:
		s := x.UTC().Format("2006-01-02")
		out.Value, out.Display = s, s
	case partialDate:
		s := fmt.Sprintf("%04d-%02d", x.Year, x.Month)
		out.Value, out.Display, out.Partial = s, s, true
	default:
		out.Value, out.Display = x, fmt.Sprint(x)
	}
	return out
}

// same is the merger's sameValue: dates compare by day.
func same(a, b *value) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	x, y := a.column(), b.column()
	if tx, ok := x.(time.Time); ok {
		ty, ok := y.(time.Time)
		if !ok {
			return false
		}
		return tx.UTC().Format("2006-01-02") == ty.UTC().Format("2006-01-02")
	}
	return x == y
}

// Status vocabularies: anime.status and work.status hold MAL's words.
var animeStatus = map[string]string{
	"FINISHED":         "Finished Airing",
	"RELEASING":        "Currently Airing",
	"NOT_YET_RELEASED": "Not yet aired",
}

var workStatus = map[string]string{
	"FINISHED":         "Finished",
	"RELEASING":        "Publishing",
	"NOT_YET_RELEASED": "Not yet published",
	"HIATUS":           "On Hiatus",
	"CANCELLED":        "Discontinued",
}

// workResolver is our work id for a source's id, or "".
type workResolver func(ctx context.Context, source, sourceID string) (string, error)

// errUnreadable is a stored record that does not decode.
var errUnreadable = errors.New("unreadable record")

// recordValues is catalog.RecordValues: a stored record's field values in
// the columns' vocabulary. A source without a field has no key. A record
// that does not decode is errUnreadable; any other error is resolve's (the
// database) and fails the request, as it fails the merger's title.
func recordValues(ctx context.Context, kind, raw string, resolve workResolver) (map[string]value, error) {
	var rec record
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return nil, fmt.Errorf("%w: %v", errUnreadable, err)
	}
	v := map[string]value{}
	for _, t := range rec.Titles {
		text := strings.TrimSpace(t.Text)
		if text == "" {
			continue
		}
		var f string
		switch t.Lang {
		case "romaji":
			f = "title_romaji"
		case "en":
			f = "title_en"
		case "ja":
			f = "title_native"
		default:
			continue
		}
		if _, ok := v[f]; !ok {
			v[f] = value{raw: text}
		}
	}
	if s := trimmed(rec.Synopsis); s != "" {
		v["synopsis"] = value{raw: s}
	}
	if rec.Status != nil {
		table := animeStatus
		if kind == "work" {
			table = workStatus
		}
		if s, ok := table[*rec.Status]; ok {
			v["status"] = value{raw: s}
		}
	}
	if d, ok := dateValue(rec.StartDate); ok {
		v["start_date"] = d
	}
	if d, ok := dateValue(rec.EndDate); ok {
		v["end_date"] = d
	}
	if kind == "anime" {
		if n := positive(rec.Episodes); n != nil {
			v["episodes"] = value{raw: *n}
		}
		if n := positive(rec.DurationMin); n != nil {
			v["duration"] = value{raw: durationText(*n, rec.Format, rec.Episodes)}
		}
	} else {
		if n := positive(rec.Chapters); n != nil {
			v["chapters"] = value{raw: *n}
		}
		if n := positive(rec.Volumes); n != nil {
			v["volumes"] = value{raw: *n}
		}
	}
	if u := trimmed(rec.ImageURL); u != "" {
		w := nominalImageWidth[rec.Ref.Source]
		if rec.ImageWidth != nil && *rec.ImageWidth > 0 {
			w = *rec.ImageWidth
		}
		v["image"] = value{raw: u, width: w}
	}
	if kind == "anime" && resolve != nil {
		for _, rel := range rec.Relations {
			if rel.Type != "source" || rel.Ref.Kind != "work" {
				continue
			}
			id, err := resolve(ctx, rel.Ref.Source, rel.Ref.SourceID)
			if err != nil {
				return nil, err
			}
			if id != "" {
				v["source_work"] = value{raw: id}
				break
			}
		}
	}
	return v, nil
}

func dateValue(d *date) (value, bool) {
	switch {
	case d == nil || d.Year == 0 || d.Month == 0:
		return value{}, false
	case d.Day == 0:
		return value{raw: partialDate{Year: d.Year, Month: d.Month}}, true
	}
	return value{raw: time.Date(d.Year, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC)}, true
}

// durationText is MAL's duration wording.
func durationText(minutes int, format *string, episodes *int) string {
	single := (format != nil && *format == "MOVIE") || (episodes != nil && *episodes == 1)
	if !single {
		return fmt.Sprintf("%d min. per ep.", minutes)
	}
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d min.", m)
	case m == 0:
		return fmt.Sprintf("%d hr.", h)
	}
	return fmt.Sprintf("%d hr. %d min.", h, m)
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func positive(n *int) *int {
	if n == nil || *n <= 0 {
		return nil
	}
	return n
}

// sourceValues is each source's answer for a title, chosen as the merger
// chooses: a source's first record (in SourceRecords' order) that reads.
type sourceValues struct {
	// vals is source to its answer; fetched when that record was fetched.
	vals    map[string]map[string]value
	fetched map[string]time.Time
	// unreadable is the index (into the records) of each record that did
	// not decode.
	unreadable map[int]bool
}

// pickRecords reads records into a sourceValues. It fails only on resolve's
// errors; an unreadable record is noted and the source's next one tried.
func pickRecords(ctx context.Context, kind string, records []repo.SourceRecord, resolve workResolver) (*sourceValues, error) {
	sv := &sourceValues{vals: map[string]map[string]value{}, fetched: map[string]time.Time{}, unreadable: map[int]bool{}}
	for i, r := range records {
		if _, seen := sv.vals[r.Source]; seen {
			continue
		}
		vals, err := recordValues(ctx, kind, r.Record, resolve)
		if errors.Is(err, errUnreadable) {
			sv.unreadable[i] = true
			continue
		}
		if err != nil {
			return nil, err
		}
		sv.vals[r.Source] = vals
		sv.fetched[r.Source] = r.FetchedAt
	}
	return sv, nil
}
