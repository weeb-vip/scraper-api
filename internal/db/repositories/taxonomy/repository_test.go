package taxonomy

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

// Runs the repository's SQL against a real Postgres. Set TAXONOMY_TEST_DSN
// to a scratch database, e.g.
// "host=127.0.0.1 port=5432 user=postgres dbname=tax_test sslmode=disable".
// The test drops and recreates the tables in testdata/schema.sql.
func testRepo(t *testing.T) (TaxonomyRepositoryImpl, *gorm.DB) {
	dsn := os.Getenv("TAXONOMY_TEST_DSN")
	if dsn == "" {
		t.Skip("TAXONOMY_TEST_DSN not set")
	}
	gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	schema, err := os.ReadFile("testdata/schema.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(schema)).Error)

	exec := func(sql string, args ...interface{}) {
		t.Helper()
		require.NoError(t, gdb.Exec(sql, args...).Error)
	}
	exec(`INSERT INTO anime (id, title_en, title_romaji) VALUES
		('00000000-0000-0000-0000-00000000000a', '', 'Sousou no Frieren'),
		('00000000-0000-0000-0000-00000000000b', 'Mushoku Tensei', NULL)`)
	exec(`INSERT INTO work (id, title_jp) VALUES ('00000000-0000-0000-0000-0000000000c0', 'ベルセルク')`)
	exec(`INSERT INTO tag (id, slug, name, category) VALUES
		(1, 'action', 'Action', 'genre'), (2, 'fantasy', 'Fantasy', 'genre'),
		(3, 'isekai', 'Isekai', 'theme'), (4, 'shounen', 'Shounen', 'demographic'),
		(5, '100_percent', '100% literal', 'format')`)
	exec(`UPDATE tag SET parent_id = 2 WHERE id = 3`)
	exec(`INSERT INTO tag_alias (source, source_key, tag_id) VALUES
		('myanimelist', 'anime:1', 1), ('anilist', 'genre:action', 1), ('anilist', 'genre:fantasy', 2)`)
	exec(`INSERT INTO media_tag (media_kind, media_id, tag_id) VALUES
		('anime', '00000000-0000-0000-0000-00000000000a', 2), ('anime', '00000000-0000-0000-0000-00000000000b', 2),
		('anime', '00000000-0000-0000-0000-00000000000b', 1)`)
	exec(`INSERT INTO media_source_tag (media_kind, media_id, source, source_key, name) VALUES
		('anime', '00000000-0000-0000-0000-00000000000a', 'anilist', 'tag:23', 'Isekai'),
		('anime', '00000000-0000-0000-0000-00000000000b', 'anilist', 'tag:23', 'Isekai'),
		('anime', '00000000-0000-0000-0000-00000000000b', 'anilist', 'genre:action', 'Action')`)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	exec(`INSERT INTO unmapped_tag (source, source_key, name, first_seen, last_seen, seen_count, example_media_kind, example_media_id) VALUES
		('anilist', 'tag:23', 'Isekai', ?, ?, 40, 'anime', '00000000-0000-0000-0000-00000000000b'),
		('anilist', 'tag:99', 'Iyashikei', ?, ?, 3, 'anime', '00000000-0000-0000-0000-00000000000a'),
		('myanimelist', 'manga:41', 'Gore 100%', ?, ?, 12, 'work', '00000000-0000-0000-0000-0000000000c0'),
		('kitsu', 'category:7', 'Magic', ?, ?, 12, 'anime', '00000000-0000-0000-0000-0000000000ff'),
		('kitsu', 'category:8', 'Space', ?, ?, 1, NULL, NULL)`,
		now, now, now, now, now, now.Add(time.Hour), now, now, now, now)
	exec(`SELECT setval(pg_get_serial_sequence('tag', 'id'), 100)`)

	return NewTaxonomyRepository(&db.DB{DB: gdb}), gdb
}

func TestListTags(t *testing.T) {
	r, _ := testRepo(t)
	ctx := context.Background()

	tags, total, err := r.ListTags(ctx, TagFilter{Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	var slugs []string
	for _, tg := range tags {
		slugs = append(slugs, tg.Slug)
	}
	assert.Equal(t, []string{"shounen", "100_percent", "action", "fantasy", "isekai"}, slugs, "by category, then name")

	fantasy := tags[3]
	assert.Equal(t, 1, fantasy.AliasCount)
	assert.Equal(t, 2, fantasy.TitleCount)
	isekai := tags[4]
	require.NotNil(t, isekai.ParentSlug)
	assert.Equal(t, "fantasy", *isekai.ParentSlug)

	tags, total, err = r.ListTags(ctx, TagFilter{Category: "genre", Search: "ACT", Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, "action", tags[0].Slug)
	assert.Equal(t, 2, tags[0].AliasCount)

	tags, total, err = r.ListTags(ctx, TagFilter{Search: "%", Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 1, total, "% is literal")
	assert.Equal(t, "100_percent", tags[0].Slug)

	tags, total, err = r.ListTags(ctx, TagFilter{Limit: 2, Offset: 4})
	require.NoError(t, err)
	assert.Equal(t, 5, total, "the total ignores paging")
	assert.Len(t, tags, 1)
}

func TestGetTagAncestorsAliases(t *testing.T) {
	r, gdb := testRepo(t)
	ctx := context.Background()

	_, err := r.GetTag(ctx, "nope")
	assert.ErrorIs(t, err, ErrNotFound)

	tag, err := r.GetTag(ctx, "action")
	require.NoError(t, err)
	assert.Equal(t, int64(1), tag.ID)

	require.NoError(t, gdb.Exec(`UPDATE tag SET parent_id = 1 WHERE id = 2`).Error)
	up, err := r.Ancestors(ctx, 3)
	require.NoError(t, err)
	assert.Equal(t, []int64{2, 1}, up, "parent first")

	// A cycle already in the table ends the walk.
	require.NoError(t, gdb.Exec(`UPDATE tag SET parent_id = 3 WHERE id = 1`).Error)
	up, err = r.Ancestors(ctx, 3)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int64{1, 2, 3}, up)

	aliases, err := r.Aliases(ctx, 1)
	require.NoError(t, err)
	require.Len(t, aliases, 2)
	assert.Equal(t, "anilist", aliases[0].Source)
	assert.Equal(t, 1, aliases[0].TitleCount)
	assert.Equal(t, "action", *aliases[0].TagSlug)
	assert.Equal(t, "seed", aliases[0].CreatedBy)

	_, err = r.GetAlias(ctx, "anilist", "tag:404")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestListUnmapped(t *testing.T) {
	r, _ := testRepo(t)
	ctx := context.Background()

	rows, total, err := r.ListUnmapped(ctx, UnmappedFilter{Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	var keys []string
	for _, u := range rows {
		keys = append(keys, u.SourceKey)
	}
	assert.Equal(t, []string{"tag:23", "manga:41", "category:7", "tag:99", "category:8"}, keys,
		"most seen first, then most recently seen")

	assert.Equal(t, "Mushoku Tensei", *rows[0].ExampleTitle)
	assert.Equal(t, "anime", *rows[0].ExampleKind)
	assert.Equal(t, "00000000-0000-0000-0000-00000000000b", *rows[0].ExampleID)
	assert.Equal(t, "ベルセルク", *rows[1].ExampleTitle, "a work's title")
	assert.Nil(t, rows[2].ExampleTitle, "the example title is gone")
	assert.NotNil(t, rows[2].ExampleID)
	assert.Equal(t, "Sousou no Frieren", *rows[3].ExampleTitle, "romaji when the English title is blank")
	assert.Nil(t, rows[4].ExampleKind)

	rows, total, err = r.ListUnmapped(ctx, UnmappedFilter{Source: "anilist", Search: "iyashi", Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, "tag:99", rows[0].SourceKey)

	_, total, err = r.ListUnmapped(ctx, UnmappedFilter{Search: "manga:", Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, 1, total, "searches the key too")

	sources, err := r.UnmappedSources(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"anilist", "kitsu", "myanimelist"}, sources)
}

func TestSaveAlias(t *testing.T) {
	r, gdb := testRepo(t)
	ctx := context.Background()
	count := func(sql string, args ...interface{}) int {
		var n int
		require.NoError(t, gdb.Raw(sql, args...).Scan(&n).Error)
		return n
	}

	// Map a queued tag to an existing one.
	res, err := r.SaveAlias(ctx, AliasWrite{Source: "anilist", SourceKey: "tag:23", TagID: ptr(int64(2)), CreatedBy: "user_admin"})
	require.NoError(t, err)
	assert.Equal(t, 2, res.Retagged, "retag_source_key's answer")
	assert.Equal(t, int64(2), *res.TagID)
	assert.Equal(t, 0, count(`SELECT count(*) FROM unmapped_tag WHERE source_key = 'tag:23'`))
	assert.Equal(t, 1, count(`SELECT count(*) FROM retag_calls WHERE source = 'anilist' AND source_key = 'tag:23'`))
	alias, err := r.GetAlias(ctx, "anilist", "tag:23")
	require.NoError(t, err)
	assert.Equal(t, "user_admin", alias.CreatedBy)
	assert.Equal(t, "fantasy", *alias.TagSlug)

	// Remap the same alias to ignored: updated in place.
	res, err = r.SaveAlias(ctx, AliasWrite{Source: "anilist", SourceKey: "tag:23", Ignored: true, CreatedBy: "user_other"})
	require.NoError(t, err)
	assert.Nil(t, res.TagID)
	alias, err = r.GetAlias(ctx, "anilist", "tag:23")
	require.NoError(t, err)
	assert.True(t, alias.Ignored)
	assert.Nil(t, alias.TagID)
	assert.Equal(t, "user_other", alias.CreatedBy)
	assert.Equal(t, 1, count(`SELECT count(*) FROM tag_alias WHERE source = 'anilist' AND source_key = 'tag:23'`))

	// Create a tag and map to it.
	res, err = r.SaveAlias(ctx, AliasWrite{Source: "anilist", SourceKey: "tag:99", CreatedBy: "user_admin",
		NewTag: &TagWrite{Slug: "iyashikei", Name: "Iyashikei", Category: "theme", ParentID: ptr(int64(2))}})
	require.NoError(t, err)
	assert.Equal(t, int64(101), *res.TagID)
	tag, err := r.GetTag(ctx, "iyashikei")
	require.NoError(t, err)
	assert.Equal(t, "fantasy", *tag.ParentSlug)
	assert.Equal(t, 1, tag.AliasCount)

	// A taken slug rolls the whole write back: no alias, still queued.
	_, err = r.SaveAlias(ctx, AliasWrite{Source: "kitsu", SourceKey: "category:7", CreatedBy: "user_admin",
		NewTag: &TagWrite{Slug: "action", Name: "Action", Category: "genre"}})
	assert.ErrorIs(t, err, ErrSlugTaken)
	assert.Equal(t, 1, count(`SELECT count(*) FROM unmapped_tag WHERE source_key = 'category:7'`))
	_, err = r.GetAlias(ctx, "kitsu", "category:7")
	assert.ErrorIs(t, err, ErrNotFound)

	// So does a failing retag.
	require.NoError(t, gdb.Exec(`CREATE OR REPLACE FUNCTION retag_source_key(p_source text, p_key text) RETURNS integer AS $$
		BEGIN RAISE EXCEPTION 'retag broke'; END; $$ LANGUAGE plpgsql`).Error)
	_, err = r.SaveAlias(ctx, AliasWrite{Source: "kitsu", SourceKey: "category:8", CreatedBy: "user_admin",
		NewTag: &TagWrite{Slug: "space", Name: "Space", Category: "setting"}})
	require.Error(t, err)
	_, err = r.GetTag(ctx, "space")
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, 1, count(`SELECT count(*) FROM unmapped_tag WHERE source_key = 'category:8'`))
}

func TestUpdateTag(t *testing.T) {
	r, _ := testRepo(t)
	ctx := context.Background()

	desc := "Characters taken to another world"
	require.NoError(t, r.UpdateTag(ctx, 3, TagWrite{Slug: "isekai", Name: "Isekai!", Category: "setting", Description: &desc, IsAdult: true}))
	tag, err := r.GetTag(ctx, "isekai")
	require.NoError(t, err)
	assert.Equal(t, "Isekai!", tag.Name)
	assert.Equal(t, "setting", tag.Category)
	assert.Equal(t, desc, *tag.Description)
	assert.True(t, tag.IsAdult)
	assert.Nil(t, tag.ParentID)

	assert.ErrorIs(t, r.UpdateTag(ctx, 3, TagWrite{Slug: "action", Name: "x", Category: "genre"}), ErrSlugTaken)
	assert.ErrorIs(t, r.UpdateTag(ctx, 999, TagWrite{Slug: "zzz", Name: "x", Category: "genre"}), ErrNotFound)
}

func ptr[T any](v T) *T { return &v }
