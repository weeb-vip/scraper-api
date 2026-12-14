package catalog_fields

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/catalog_fields"
)

var now = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

const animeID = "00000000-0000-0000-0000-00000000000a"

// fakeRepo is the catalog tables in memory.
type fakeRepo struct {
	prec    []repo.Precedence
	titles  map[string]*repo.Title
	prov    map[string][]repo.Provenance
	records map[string][]repo.SourceRecord
	works   map[string]string // source/sourceID -> work id
	// worksErr fails WorkBySourceID; reloadErr fails Precedence once a
	// save has gone through.
	worksErr  error
	reloadErr error
	precErr   error

	saved    map[string][]string
	savedBy  string
	reset    string
	locks    []lockCall
	used     []useCall
	searched string
}

type lockCall struct {
	column, source string
	locked         bool
	by             string
}

type useCall struct {
	column string
	value  any
	source string
	by     string
}

func (f *fakeRepo) Precedence(context.Context) ([]repo.Precedence, error) {
	if f.precErr != nil {
		return nil, f.precErr
	}
	return f.prec, nil
}

func (f *fakeRepo) SavePrecedence(_ context.Context, kind string, lists map[string][]string, by string) ([]string, error) {
	f.saved, f.savedBy = lists, by
	f.precErr = f.reloadErr
	var changed []string
	for i, p := range f.prec {
		if l, ok := lists[p.Field]; ok && p.MediaKind == kind {
			f.prec[i].Sources = l
			changed = append(changed, p.Field)
		}
	}
	return changed, nil
}

func (f *fakeRepo) ResetPrecedence(_ context.Context, kind, field, _ string) (bool, error) {
	f.reset = kind + "/" + field
	for i, p := range f.prec {
		if p.MediaKind == kind && p.Field == field {
			f.prec[i].Sources = p.DefaultSources
			return true, nil
		}
	}
	return false, repo.ErrNotFound
}

func (f *fakeRepo) Title(_ context.Context, _ string, id string) (*repo.Title, error) {
	if t, ok := f.titles[id]; ok {
		return t, nil
	}
	return nil, repo.ErrNotFound
}

func (f *fakeRepo) Provenance(_ context.Context, _ string, id string) ([]repo.Provenance, error) {
	return f.prov[id], nil
}

func (f *fakeRepo) SourceRecords(_ context.Context, _ string, id string) ([]repo.SourceRecord, error) {
	return f.records[id], nil
}

func (f *fakeRepo) WorkBySourceID(_ context.Context, source, sourceID string) (*repo.TitleRef, error) {
	if f.worksErr != nil {
		return nil, f.worksErr
	}
	if id, ok := f.works[source+"/"+sourceID]; ok {
		return &repo.TitleRef{ID: id}, nil
	}
	return nil, nil
}

func (f *fakeRepo) Search(_ context.Context, _ string, q string, _ int) ([]repo.TitleRef, error) {
	f.searched = q
	return nil, nil
}

func (f *fakeRepo) SetLock(_ context.Context, _, _, column, source string, locked bool, by string) error {
	f.locks = append(f.locks, lockCall{column, source, locked, by})
	return nil
}

func (f *fakeRepo) UseValue(_ context.Context, _, _, column string, value any, source, by string) error {
	f.used = append(f.used, useCall{column, value, source, by})
	return nil
}

func ptr[T any](v T) *T { return &v }

func seeded() []repo.Precedence {
	row := func(kind, field string, list ...string) repo.Precedence {
		return repo.Precedence{MediaKind: kind, Field: field, Sources: list, DefaultSources: list, UpdatedAt: now, UpdatedBy: "seed"}
	}
	t := []string{"anilist", "myanimelist", "kitsu"}
	return []repo.Precedence{
		row("anime", "title_romaji", t...), row("anime", "title_en", t...), row("anime", "title_native", t...),
		row("anime", "synopsis", t...), row("anime", "start_date", "anilist", "myanimelist"),
		row("anime", "end_date", "anilist", "myanimelist"), row("anime", "status", "anilist", "myanimelist"),
		row("anime", "episodes", "myanimelist", "anilist"), row("anime", "duration", "myanimelist", "anilist"),
		row("anime", "source_work", "anilist", "myanimelist"),
		row("work", "status", "mangaupdates", "myanimelist", "anilist"),
		row("work", "chapters", "mangaupdates", "myanimelist", "anilist"),
	}
}

func recordJSON(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func newService(t *testing.T) (*CatalogFieldsService, *fakeRepo) {
	f := &fakeRepo{
		prec: seeded(),
		titles: map[string]*repo.Title{animeID: {
			ID: animeID, TitleEn: ptr("MAL English"), TitleRomaji: ptr("Hagane"), Synopsis: ptr("MAL synopsis"),
			Episodes: ptr(64), Image: ptr("https://cdn.myanimelist.net/a.jpg"),
			StartDate: ptr(time.Date(2009, 4, 5, 0, 0, 0, 0, time.UTC)),
		}},
		prov: map[string][]repo.Provenance{animeID: {
			{Field: "synopsis", Source: "myanimelist", Locked: true, LockedBy: ptr("admin@weeb.vip"), UpdatedAt: now},
			{Field: "title_romaji", Source: "anilist", UpdatedAt: now},
		}},
		records: map[string][]repo.SourceRecord{animeID: {
			{Source: "anilist", SourceID: "5114", URL: ptr("https://anilist.co/anime/5114"), FetchedAt: now.Add(-100 * 24 * time.Hour),
				Record: recordJSON(t, map[string]any{
					"Ref":      map[string]string{"Kind": "anime", "Source": "anilist", "SourceID": "5114"},
					"Titles":   []map[string]string{{"Lang": "romaji", "Text": "Hagane"}, {"Lang": "en", "Text": "AniList English"}},
					"Synopsis": "AniList synopsis", "Status": "FINISHED", "Format": "TV",
					"StartDate": map[string]int{"Year": 2009, "Month": 4, "Day": 5},
					"EndDate":   map[string]int{"Year": 2010, "Month": 7},
					"Episodes":  64, "DurationMin": 24,
					"ImageURL": "https://s4.anilist.co/x.jpg", "ImageWidth": 460,
					"Relations": []map[string]any{{"Type": "source", "Ref": map[string]string{"Kind": "work", "Source": "anilist", "SourceID": "30002"}}},
				})},
			{Source: "kitsu", SourceID: "k1", FetchedAt: now.Add(-time.Hour),
				Record: recordJSON(t, map[string]any{
					"Ref":      map[string]string{"Kind": "anime", "Source": "kitsu", "SourceID": "k1"},
					"Synopsis": "Kitsu synopsis",
					"Titles":   []map[string]string{{"Lang": "en", "Text": "Kitsu English"}},
				})},
		}},
		works: map[string]string{"anilist/30002": "00000000-0000-0000-0000-0000000000c0"},
	}
	return &CatalogFieldsService{Repo: f, Now: func() time.Time { return now }}, f
}

func field(t *testing.T, v *TitleView, name string) FieldView {
	for _, f := range v.Fields {
		if f.Field == name {
			return f
		}
	}
	t.Fatalf("no field %s", name)
	return FieldView{}
}

func TestTitleFieldsShowsEverySourceAndTheOrder(t *testing.T) {
	s, _ := newService(t)
	v, err := s.TitleFields(context.Background(), "anime", animeID)
	require.NoError(t, err)
	assert.Equal(t, "MAL English", v.Title)
	assert.Equal(t, 90, v.StaleAfterDays)
	require.Len(t, v.Sources, 2)
	assert.True(t, v.Sources[0].Stale, "AniList's record is 100 days old")
	assert.False(t, v.Sources[1].Stale)

	en := field(t, v, "title_en")
	assert.Equal(t, "MAL English", en.Current.Display)
	assert.Equal(t, "myanimelist", en.Source)
	assert.True(t, en.SourceAssumed, "no provenance row: taken to be MAL's")
	assert.Equal(t, []string{"myanimelist", "kitsu", "anilist"}, en.Order, "stale AniList demoted to the end")
	require.Len(t, en.Candidates, 3)
	assert.Equal(t, Candidate{Source: "myanimelist", Label: "MyAnimeList", Rank: 1, Listed: true}, en.Candidates[0])
	assert.Equal(t, "Kitsu English", en.Candidates[1].Value.Display)
	assert.Equal(t, "AniList English", en.Candidates[2].Value.Display)
	assert.True(t, en.Candidates[2].Stale)
	assert.Equal(t, "myanimelist", en.NextPick, "MAL's row value stands for MAL, first once AniList is stale")

	syn := field(t, v, "synopsis")
	assert.True(t, syn.Locked)
	assert.Equal(t, "admin@weeb.vip", *syn.LockedBy)
	assert.Equal(t, "", syn.NextPick, "a locked field is never overwritten")

	romaji := field(t, v, "title_romaji")
	assert.Equal(t, "anilist", romaji.Source)
	assert.True(t, romaji.Candidates[2].MatchesCurrent)

	end := field(t, v, "end_date")
	assert.Nil(t, end.Current)
	assert.Equal(t, "2010-07", end.Candidates[1].Value.Value)
	assert.True(t, end.Candidates[1].Value.Partial)
	assert.Equal(t, "anilist", end.NextPick, "a month-only date fills an empty column")

	status := field(t, v, "status")
	assert.Equal(t, "Finished Airing", status.Candidates[1].Value.Value, "AniList's enum in MAL's words")

	dur := field(t, v, "duration")
	assert.Equal(t, "24 min. per ep.", dur.Candidates[1].Value.Value)

	work := field(t, v, "source_work")
	assert.Equal(t, "00000000-0000-0000-0000-0000000000c0", work.Candidates[1].Value.Value, "relation resolved to our work")

	img := field(t, v, "image")
	assert.Nil(t, img.Order, "the image has no list")
	assert.Equal(t, "anilist", img.Candidates[0].Source, "widest first")
	assert.Equal(t, 460, img.Candidates[0].Value.Width)
	assert.Equal(t, "anilist", img.NextPick, "460px beats MAL's 225px")
}

func TestTitleFieldsSourceNotListedNeverPicked(t *testing.T) {
	s, f := newService(t)
	f.prec[1].Sources = []string{"anilist"}     // title_en: only AniList
	f.records[animeID] = f.records[animeID][1:] // and only Kitsu has a record
	v, err := s.TitleFields(context.Background(), "anime", animeID)
	require.NoError(t, err)
	en := field(t, v, "title_en")
	assert.Equal(t, []string{"anilist"}, en.Order)
	require.Len(t, en.Candidates, 2)
	assert.Equal(t, 0, en.Candidates[1].Rank)
	assert.False(t, en.Candidates[1].Listed)
	assert.Equal(t, "", en.NextPick, "Kitsu is not in the list; AniList has nothing")
}

func TestTitleFieldsBadIDIsNotFound(t *testing.T) {
	s, _ := newService(t)
	_, err := s.TitleFields(context.Background(), "anime", "nope")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = s.TitleFields(context.Background(), "anime", "00000000-0000-0000-0000-000000000099")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = s.TitleFields(context.Background(), "film", animeID)
	assert.ErrorIs(t, err, ErrInvalid)
}

func TestUseSourceWritesTheColumnAndLocks(t *testing.T) {
	s, f := newService(t)
	_, err := s.UseSource(context.Background(), "anime", animeID, "title_en", "kitsu", "me@weeb.vip")
	require.NoError(t, err)
	assert.Equal(t, []useCall{{"title_en", "Kitsu English", "kitsu", "me@weeb.vip"}}, f.used)

	// By column name too, and a month-only date is the first of the month.
	_, err = s.UseSource(context.Background(), "anime", animeID, "end_date", "anilist", "me@weeb.vip")
	require.NoError(t, err)
	assert.Equal(t, time.Date(2010, 7, 1, 0, 0, 0, 0, time.UTC), f.used[1].value)

	_, err = s.UseSource(context.Background(), "anime", animeID, "episodes", "kitsu", "me@weeb.vip")
	assert.ErrorIs(t, err, ErrInvalid, "Kitsu has no episode count")
	assert.Contains(t, err.Error(), "Kitsu has no episodes")
	_, err = s.UseSource(context.Background(), "anime", animeID, "chapters", "anilist", "me@weeb.vip")
	assert.ErrorIs(t, err, ErrInvalid, "not an anime field")
	assert.Len(t, f.used, 2)
}

func TestSetLockKeepsTheSource(t *testing.T) {
	s, f := newService(t)
	_, err := s.SetLock(context.Background(), "anime", animeID, "title_romaji", true, "me@weeb.vip")
	require.NoError(t, err)
	_, err = s.SetLock(context.Background(), "anime", animeID, "title_jp", true, "me@weeb.vip")
	require.NoError(t, err)
	_, err = s.SetLock(context.Background(), "anime", animeID, "synopsis", false, "me@weeb.vip")
	require.NoError(t, err)
	assert.Equal(t, []lockCall{
		{"title_romaji", "anilist", true, "me@weeb.vip"},
		{"title_jp", "myanimelist", true, "me@weeb.vip"}, // no row: MAL's, as the merger assumes
		{"synopsis", "myanimelist", false, "me@weeb.vip"},
	}, f.locks)
}

func TestPrecedenceView(t *testing.T) {
	s, f := newService(t)
	f.prec[3].Sources = []string{"myanimelist", "bogus"}
	v, err := s.Precedence(context.Background())
	require.NoError(t, err)
	require.Len(t, v.Kinds, 2)
	anime := v.Kinds[0]
	assert.Equal(t, "Anime", anime.Label)
	assert.Len(t, anime.Sources, 3)
	require.Len(t, anime.Fields, 11)
	assert.True(t, anime.Fields[0].IsDefault)
	syn := anime.Fields[3]
	assert.Equal(t, "synopsis", syn.Field)
	assert.False(t, syn.IsDefault)
	assert.Equal(t, []string{"bogus"}, syn.Ignored)
	img := anime.Fields[9]
	assert.True(t, img.Resolution)
	assert.Nil(t, img.Sources)

	work := v.Kinds[1]
	assert.Equal(t, "Manga", work.Label)
	assert.Len(t, work.Sources, 5)
	assert.Len(t, work.Fields, 3, "rows present + the image")
}

func TestSavePrecedenceValidates(t *testing.T) {
	s, f := newService(t)
	ctx := context.Background()
	for _, bad := range []map[string][]string{
		nil,
		{"title_en": {}},
		{"title_en": {"anilist", "anilist"}},
		{"title_en": {"mangaupdates"}}, // a work source only
		{"title_jp": {"anilist"}},      // a column, not a field
		{"image": {"anilist"}},
		{"chapters": {"anilist"}},
	} {
		_, err := s.SavePrecedence(ctx, "anime", bad, "me")
		assert.ErrorIs(t, err, ErrInvalid, "%v", bad)
	}
	_, err := s.SavePrecedence(ctx, "film", map[string][]string{"title_en": {"anilist"}}, "me")
	assert.ErrorIs(t, err, ErrInvalid)
	assert.Nil(t, f.saved)

	res, err := s.SavePrecedence(ctx, "manga", map[string][]string{"status": {"anilist", "mangadex"}}, "me@weeb.vip")
	require.NoError(t, err)
	assert.Equal(t, []string{"status"}, res.Changed)
	assert.Equal(t, "me@weeb.vip", f.savedBy)
	assert.Equal(t, []string{"anilist", "mangadex"}, res.Precedence.Kinds[1].Fields[0].Sources)
	assert.Equal(t, map[string][]string{"status": {"anilist", "mangadex"}}, res.Saved)
}

// The save committed; failing to read the lists back afterwards does not
// make it look failed.
func TestSavePrecedenceSucceedsWhenTheReloadFails(t *testing.T) {
	s, f := newService(t)
	f.reloadErr = errors.New("connection reset")
	res, err := s.SavePrecedence(context.Background(), "anime", map[string][]string{"synopsis": {"kitsu"}}, "me")
	require.NoError(t, err)
	assert.Nil(t, res.Precedence, "not reloaded")
	assert.Equal(t, []string{"synopsis"}, res.Changed)
	assert.Equal(t, map[string][]string{"synopsis": {"kitsu"}}, res.Saved)
}

func TestResetPrecedence(t *testing.T) {
	s, f := newService(t)
	f.prec[0].Sources = []string{"kitsu"}
	view, err := s.ResetPrecedence(context.Background(), "anime", "title_romaji", "me")
	require.NoError(t, err)
	assert.Equal(t, "anime/title_romaji", f.reset)
	assert.True(t, view.Kinds[0].Fields[0].IsDefault)
	_, err = s.ResetPrecedence(context.Background(), "anime", "image", "me")
	assert.ErrorIs(t, err, ErrInvalid)
}

func TestSearchTrimsAndNeedsAKind(t *testing.T) {
	s, f := newService(t)
	out, err := s.Search(context.Background(), "manga", "  berserk ")
	require.NoError(t, err)
	assert.NotNil(t, out)
	assert.Equal(t, "berserk", f.searched)
	_, err = s.Search(context.Background(), "", "x")
	assert.ErrorIs(t, err, ErrInvalid)
}

func TestDurationText(t *testing.T) {
	assert.Equal(t, "24 min. per ep.", durationText(24, ptr("TV"), ptr(12)))
	assert.Equal(t, "1 hr. 55 min.", durationText(115, ptr("MOVIE"), ptr(1)))
	assert.Equal(t, "2 hr.", durationText(120, ptr("MOVIE"), nil))
	assert.Equal(t, "45 min.", durationText(45, ptr("SPECIAL"), ptr(1)))
}

func TestWorkValues(t *testing.T) {
	vals, err := recordValues(context.Background(), "work", `{"Ref":{"Source":"mangaupdates"},"Status":"HIATUS","Chapters":120,"Volumes":0,"Episodes":3}`, nil)
	require.NoError(t, err)
	assert.Equal(t, "On Hiatus", vals["status"].raw)
	assert.Equal(t, 120, vals["chapters"].raw)
	assert.NotContains(t, vals, "volumes", "0 is not a value")
	assert.NotContains(t, vals, "episodes", "not a work field")
}

func badRecord(source, id string) repo.SourceRecord {
	return repo.SourceRecord{Source: source, SourceID: id, FetchedAt: now.Add(-time.Hour), Record: "{not json"}
}

// A database error resolving a relation is the request's error, not an
// unreadable record.
func TestTitleFieldsResolverErrorIsNotUnreadable(t *testing.T) {
	s, f := newService(t)
	f.worksErr = errors.New("connection refused")
	_, err := s.TitleFields(context.Background(), "anime", animeID)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "connection refused")

	_, err = s.UseSource(context.Background(), "anime", animeID, "synopsis", "kitsu", "me")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrInvalid)
}

func TestRecordValuesSeparatesUnreadableFromLookupErrors(t *testing.T) {
	_, err := recordValues(context.Background(), "anime", "{not json", nil)
	assert.ErrorIs(t, err, errUnreadable)
	failing := func(context.Context, string, string) (string, error) { return "", errors.New("db down") }
	raw := `{"Relations":[{"Type":"source","Ref":{"Kind":"work","Source":"anilist","SourceID":"1"}}]}`
	_, err = recordValues(context.Background(), "anime", raw, failing)
	require.Error(t, err)
	assert.NotErrorIs(t, err, errUnreadable)
}

// A source's first readable record is its answer, as in the merger: an
// unreadable one ahead of it does not hide it, for the view or for "use".
func TestFirstReadableRecordPerSource(t *testing.T) {
	s, f := newService(t)
	recs := f.records[animeID]
	f.records[animeID] = append([]repo.SourceRecord{badRecord("kitsu", "k0")}, recs...)
	v, err := s.TitleFields(context.Background(), "anime", animeID)
	require.NoError(t, err)
	syn := field(t, v, "synopsis")
	var kitsu *Candidate
	for i := range syn.Candidates {
		if syn.Candidates[i].Source == "kitsu" {
			kitsu = &syn.Candidates[i]
		}
	}
	require.NotNil(t, kitsu)
	require.NotNil(t, kitsu.Value)
	assert.Equal(t, "Kitsu synopsis", kitsu.Value.Display)
	assert.True(t, v.Sources[0].Unreadable || v.Sources[1].Unreadable, "the unreadable record is flagged")

	_, err = s.UseSource(context.Background(), "anime", animeID, "synopsis", "kitsu", "me")
	require.NoError(t, err)
	require.Len(t, f.used, 1)
	assert.Equal(t, "Kitsu synopsis", f.used[0].value)

	// Every record of the source unreadable: invalid, with nothing written.
	f.records[animeID] = []repo.SourceRecord{badRecord("kitsu", "k0"), badRecord("kitsu", "k2")}
	_, err = s.UseSource(context.Background(), "anime", animeID, "synopsis", "kitsu", "me")
	assert.ErrorIs(t, err, ErrInvalid)
	assert.Len(t, f.used, 1)
}

// As in the merger, a source with any stored record is live, even one that
// cannot be read: the row's value from it keeps standing.
func TestUnreadableRecordIsStillLive(t *testing.T) {
	s, f := newService(t)
	f.prov[animeID] = append(f.prov[animeID], repo.Provenance{Field: "title_en", Source: "anilist", UpdatedAt: now})
	f.records[animeID] = []repo.SourceRecord{
		badRecord("anilist", "5114"),
		{Source: "kitsu", SourceID: "k1", FetchedAt: now.Add(-time.Hour),
			Record: `{"Titles":[{"Lang":"en","Text":"Kitsu English"}]}`},
	}
	v, err := s.TitleFields(context.Background(), "anime", animeID)
	require.NoError(t, err)
	en := field(t, v, "title_en")
	assert.Equal(t, "anilist", en.Source)
	assert.Equal(t, "anilist", en.NextPick, "AniList's row value still stands")
}
