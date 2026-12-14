package catalog_fields

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/weeb-vip/scraper-api/internal/db"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	animeID = "00000000-0000-0000-0000-00000000000a"
	workID  = "00000000-0000-0000-0000-0000000000c0"
)

// Runs the repository's SQL against a real Postgres. Set CATALOG_TEST_DSN
// to a scratch database, e.g.
// "host=127.0.0.1 port=5432 user=postgres dbname=catalog_test sslmode=disable".
// The test drops and recreates the tables in testdata/schema.sql.
func testRepo(t *testing.T) (CatalogFieldsRepositoryImpl, *gorm.DB) {
	dsn := os.Getenv("CATALOG_TEST_DSN")
	if dsn == "" {
		t.Skip("CATALOG_TEST_DSN not set")
	}
	gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	schema, err := os.ReadFile("testdata/schema.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(schema)).Error)
	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, gdb.Exec(sql, args...).Error)
	}
	exec(`INSERT INTO anime (id, title_en, title_jp, title_romaji, synopsis, episodes, status, start_date, mal_id, source_work_id, updated_at)
		VALUES (?, 'Fullmetal Alchemist: Brotherhood', '鋼の錬金術師', 'Hagane no Renkinjutsushi', 'MAL synopsis', 64,
		        'Finished Airing', '2009-04-05', 5114, ?, '2020-01-01')`, animeID, workID)
	exec(`INSERT INTO work (id, title_en, mal_id, chapters, published_from) VALUES (?, 'Fullmetal Alchemist', 25, 116, '2001-07-12')`, workID)
	exec(`INSERT INTO external_id (media_kind, source, source_id, media_id, url, retired_at) VALUES
		('anime', 'anilist', '5114', ?, 'https://anilist.co/anime/5114', NULL),
		('anime', 'kitsu', '3936', ?, NULL, now()),
		('work', 'anilist', '30025', ?, NULL, NULL),
		('work', 'mangadex', 'md-gone', ?, NULL, now())`, animeID, animeID, workID, workID)
	exec(`INSERT INTO source_record (media_kind, source, source_id, record, fetched_at) VALUES
		('anime', 'anilist', '5114', '{"Synopsis": "AniList synopsis"}', '2026-12-01'),
		('anime', 'kitsu', '3936', '{"Synopsis": "Retired Kitsu synopsis"}', '2026-12-01'),
		('anime', 'anilist', '99', '{"Synopsis": "Not ours"}', '2026-12-01')`)
	exec(`INSERT INTO field_provenance (media_kind, media_id, field, source) VALUES ('anime', ?, 'synopsis', 'myanimelist')`, animeID)
	return NewCatalogFieldsRepository(&db.DB{DB: gdb}), gdb
}

func TestPrecedenceRoundTrip(t *testing.T) {
	r, _ := testRepo(t)
	ctx := context.Background()
	rows, err := r.Precedence(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 19)
	assert.Equal(t, Precedence{MediaKind: "anime", Field: "duration", Sources: []string{"myanimelist", "anilist"},
		DefaultSources: []string{"myanimelist", "anilist"}, UpdatedAt: rows[0].UpdatedAt, UpdatedBy: "seed"}, rows[0])

	changed, err := r.SavePrecedence(ctx, "anime", map[string][]string{
		"synopsis": {"myanimelist", "anilist"},
		"title_en": {"anilist", "myanimelist", "kitsu"}, // unchanged
	}, "me@weeb.vip")
	require.NoError(t, err)
	assert.Equal(t, []string{"synopsis"}, changed)

	_, err = r.SavePrecedence(ctx, "anime", map[string][]string{"synopsis": {"kitsu"}, "chapters": {"anilist"}}, "me")
	assert.ErrorIs(t, err, ErrNotFound, "anime has no chapters row")

	rows, err = r.Precedence(ctx)
	require.NoError(t, err)
	byField := map[string]Precedence{}
	for _, p := range rows {
		if p.MediaKind == "anime" {
			byField[p.Field] = p
		}
	}
	assert.Equal(t, []string{"myanimelist", "anilist"}, byField["synopsis"].Sources, "the failed save wrote nothing")
	assert.Equal(t, "me@weeb.vip", byField["synopsis"].UpdatedBy)
	assert.Equal(t, "seed", byField["title_en"].UpdatedBy)

	reset, err := r.ResetPrecedence(ctx, "anime", "synopsis", "you@weeb.vip")
	require.NoError(t, err)
	assert.True(t, reset)
	reset, err = r.ResetPrecedence(ctx, "anime", "synopsis", "you@weeb.vip")
	require.NoError(t, err)
	assert.False(t, reset, "already the default")
	_, err = r.ResetPrecedence(ctx, "anime", "image", "me")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestTitleAndSources(t *testing.T) {
	r, _ := testRepo(t)
	ctx := context.Background()
	a, err := r.Title(ctx, "anime", animeID)
	require.NoError(t, err)
	assert.Equal(t, "鋼の錬金術師", *a.TitleNative)
	assert.Equal(t, 64, *a.Episodes)
	assert.Equal(t, workID, *a.SourceWork)
	assert.Nil(t, a.Chapters)

	w, err := r.Title(ctx, "work", workID)
	require.NoError(t, err)
	assert.Equal(t, 116, *w.Chapters)
	assert.Equal(t, 2001, w.StartDate.Year(), "published_from as start_date")

	_, err = r.Title(ctx, "work", animeID)
	assert.ErrorIs(t, err, ErrNotFound)

	recs, err := r.SourceRecords(ctx, "anime", animeID)
	require.NoError(t, err)
	require.Len(t, recs, 1, "the retired Kitsu id and another title's record are left out")
	assert.Equal(t, "anilist", recs[0].Source)
	assert.Equal(t, "https://anilist.co/anime/5114", *recs[0].URL)
	assert.JSONEq(t, `{"Synopsis": "AniList synopsis"}`, recs[0].Record)

	ref, err := r.WorkBySourceID(ctx, "anilist", "30025")
	require.NoError(t, err)
	assert.Equal(t, workID, ref.ID)
	ref, err = r.WorkBySourceID(ctx, "anilist", "1")
	require.NoError(t, err)
	assert.Nil(t, ref)
	ref, err = r.WorkBySourceID(ctx, "mangadex", "md-gone")
	require.NoError(t, err)
	assert.Nil(t, ref, "a retired id names no work, as in the merger")

	found, err := r.Search(ctx, "anime", "brother", 10)
	require.NoError(t, err)
	require.Len(t, found, 1)
	found, err = r.Search(ctx, "work", "25", 10)
	require.NoError(t, err)
	require.Len(t, found, 1, "by MAL id")
	// A title without a MAL id that only mentions the number does not sort
	// above the exact MAL id match (NULL sorts first under DESC).
	gdbExec(t, r, `INSERT INTO anime (id, title_en) VALUES ('00000000-0000-0000-0000-00000000000b', 'Episode 5114 fan cut')`)
	found, err = r.Search(ctx, "anime", "5114", 10)
	require.NoError(t, err)
	require.Len(t, found, 2)
	assert.Equal(t, animeID, found[0].ID, "the MAL id match first")
	found, err = r.Search(ctx, "anime", "100%_", 10)
	require.NoError(t, err)
	assert.Empty(t, found, "wildcards are literal")
}

func TestLocksAndUseValue(t *testing.T) {
	r, gdb := testRepo(t)
	ctx := context.Background()
	prov := func(field string) Provenance {
		rows, err := r.Provenance(ctx, "anime", animeID)
		require.NoError(t, err)
		for _, p := range rows {
			if p.Field == field {
				return p
			}
		}
		return Provenance{}
	}

	require.NoError(t, r.SetLock(ctx, "anime", animeID, "synopsis", "admin", true, "me@weeb.vip"))
	p := prov("synopsis")
	assert.True(t, p.Locked)
	assert.Equal(t, "myanimelist", p.Source, "an existing row keeps its source")
	assert.Equal(t, "me@weeb.vip", *p.LockedBy)

	require.NoError(t, r.SetLock(ctx, "anime", animeID, "synopsis", "admin", false, "me@weeb.vip"))
	p = prov("synopsis")
	assert.False(t, p.Locked)
	assert.Nil(t, p.LockedBy, "cleared on unlock")

	require.NoError(t, r.SetLock(ctx, "anime", animeID, "episodes", "myanimelist", true, "me@weeb.vip"))
	assert.Equal(t, "myanimelist", prov("episodes").Source, "a new row takes the source given")

	require.NoError(t, r.UseValue(ctx, "anime", animeID, "synopsis", "AniList synopsis", "anilist", "me@weeb.vip"))
	p = prov("synopsis")
	assert.Equal(t, "anilist", p.Source)
	assert.True(t, p.Locked)
	var row struct {
		Synopsis  string
		UpdatedAt time.Time
	}
	require.NoError(t, gdb.Raw(`SELECT synopsis, updated_at FROM anime WHERE id = ?`, animeID).Scan(&row).Error)
	assert.Equal(t, "AniList synopsis", row.Synopsis)
	assert.True(t, row.UpdatedAt.After(time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)), "updated_at moves")

	require.NoError(t, r.UseValue(ctx, "anime", animeID, "end_date", time.Date(2010, 7, 1, 0, 0, 0, 0, time.UTC), "anilist", "me"))
	require.NoError(t, r.UseValue(ctx, "anime", animeID, "source_work_id", workID, "anilist", "me"))
	require.NoError(t, r.UseValue(ctx, "work", workID, "published_to", time.Date(2010, 6, 11, 0, 0, 0, 0, time.UTC), "anilist", "me"))

	assert.ErrorIs(t, r.UseValue(ctx, "anime", animeID, "mal_id", 1, "anilist", "me"), ErrNotFound, "not a merged column")
	assert.ErrorIs(t, r.UseValue(ctx, "anime", "00000000-0000-0000-0000-000000000099", "synopsis", "x", "anilist", "me"), ErrNotFound)
	var n int64
	require.NoError(t, gdb.Raw(`SELECT count(*) FROM field_provenance WHERE media_id = '00000000-0000-0000-0000-000000000099'`).Scan(&n).Error)
	assert.Zero(t, n, "no provenance for a missing title")
}

func gdbExec(t *testing.T, r CatalogFieldsRepositoryImpl, sql string, args ...any) {
	t.Helper()
	require.NoError(t, r.(*CatalogFieldsRepository).db.DB.Exec(sql, args...).Error)
}
