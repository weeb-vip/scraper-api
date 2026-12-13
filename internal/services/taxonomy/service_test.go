package taxonomy

import (
	"context"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/taxonomy"
)

// fakeRepo keeps tags and aliases in maps and records what SaveAlias got.
// retag answers SaveAlias's retag_source_key call.
type fakeRepo struct {
	tags    map[string]*repo.Tag
	aliases map[[2]string]*repo.Alias
	queue   map[[2]string]bool
	nextID  int64
	retag   int
	saved   []repo.AliasWrite
	updated []repo.TagWrite
	lastTF  repo.TagFilter
	lastUF  repo.UnmappedFilter
}

func newFakeRepo(tags ...repo.Tag) *fakeRepo {
	f := &fakeRepo{tags: map[string]*repo.Tag{}, aliases: map[[2]string]*repo.Alias{}, queue: map[[2]string]bool{}, nextID: 100, retag: 7}
	for i := range tags {
		t := tags[i]
		f.tags[t.Slug] = &t
	}
	return f
}

func (f *fakeRepo) byID(id int64) *repo.Tag {
	for _, t := range f.tags {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func (f *fakeRepo) ListTags(_ context.Context, tf repo.TagFilter) ([]repo.Tag, int, error) {
	f.lastTF = tf
	var out []repo.Tag
	for _, t := range f.tags {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, len(out), nil
}

func (f *fakeRepo) GetTag(_ context.Context, slug string) (*repo.Tag, error) {
	t, ok := f.tags[slug]
	if !ok {
		return nil, repo.ErrNotFound
	}
	c := *t
	return &c, nil
}

func (f *fakeRepo) Ancestors(_ context.Context, id int64) ([]int64, error) {
	var out []int64
	seen := map[int64]bool{}
	for t := f.byID(id); t != nil && t.ParentID != nil && !seen[*t.ParentID]; t = f.byID(*t.ParentID) {
		seen[*t.ParentID] = true
		out = append(out, *t.ParentID)
	}
	return out, nil
}

func (f *fakeRepo) UpdateTag(_ context.Context, id int64, w repo.TagWrite) error {
	t := f.byID(id)
	if t == nil {
		return repo.ErrNotFound
	}
	f.updated = append(f.updated, w)
	t.Name, t.Category, t.Description, t.IsAdult, t.ParentID = w.Name, w.Category, w.Description, w.IsAdult, w.ParentID
	return nil
}

func (f *fakeRepo) Aliases(_ context.Context, tagID int64) ([]repo.Alias, error) {
	var out []repo.Alias
	for _, a := range f.aliases {
		if a.TagID != nil && *a.TagID == tagID {
			out = append(out, *a)
		}
	}
	return out, nil
}

func (f *fakeRepo) GetAlias(_ context.Context, source, key string) (*repo.Alias, error) {
	a, ok := f.aliases[[2]string{source, key}]
	if !ok {
		return nil, repo.ErrNotFound
	}
	return a, nil
}

func (f *fakeRepo) ListUnmapped(_ context.Context, uf repo.UnmappedFilter) ([]repo.Unmapped, int, error) {
	f.lastUF = uf
	return []repo.Unmapped{{Source: "anilist", SourceKey: "tag:23", Name: "Isekai", SeenCount: 4}}, 31, nil
}

func (f *fakeRepo) UnmappedSources(context.Context) ([]string, error) {
	return []string{"anilist", "myanimelist"}, nil
}

func (f *fakeRepo) SaveAlias(_ context.Context, w repo.AliasWrite) (*repo.AliasResult, error) {
	f.saved = append(f.saved, w)
	tagID := w.TagID
	if w.NewTag != nil {
		if _, ok := f.tags[w.NewTag.Slug]; ok {
			return nil, repo.ErrSlugTaken
		}
		f.nextID++
		id := f.nextID
		f.tags[w.NewTag.Slug] = &repo.Tag{ID: id, Slug: w.NewTag.Slug, Name: w.NewTag.Name, Category: w.NewTag.Category,
			IsAdult: w.NewTag.IsAdult, ParentID: w.NewTag.ParentID, Description: w.NewTag.Description}
		tagID = &id
	}
	if w.Ignored {
		tagID = nil
	}
	f.aliases[[2]string{w.Source, w.SourceKey}] = &repo.Alias{Source: w.Source, SourceKey: w.SourceKey, TagID: tagID, Ignored: w.Ignored, CreatedBy: w.CreatedBy}
	delete(f.queue, [2]string{w.Source, w.SourceKey})
	return &repo.AliasResult{TagID: tagID, Retagged: f.retag}, nil
}

func i64(v int64) *int64   { return &v }
func str(v string) *string { return &v }

// action (1) > shounen-action (2) > battle (3); romance (4) on its own.
func seeded() *fakeRepo {
	return newFakeRepo(
		repo.Tag{ID: 1, Slug: "action", Name: "Action", Category: "genre"},
		repo.Tag{ID: 2, Slug: "shounen-action", Name: "Shounen action", Category: "genre", ParentID: i64(1)},
		repo.Tag{ID: 3, Slug: "battle", Name: "Battle", Category: "theme", ParentID: i64(2)},
		repo.Tag{ID: 4, Slug: "romance", Name: "Romance", Category: "genre"},
	)
}

var ctx = context.Background()

const admin = "user_admin"

func TestMapSourceTag(t *testing.T) {
	f := seeded()
	f.queue[[2]string{"anilist", "genre:action"}] = true
	svc := NewTaxonomyService(f)

	change, err := svc.MapSourceTag(ctx, admin, "anilist", "genre:action", "action")
	require.NoError(t, err)
	assert.Equal(t, 7, change.Retagged)
	assert.Equal(t, "action", change.Tag.Slug)
	assert.False(t, change.Ignored)
	require.Len(t, f.saved, 1)
	assert.Equal(t, repo.AliasWrite{Source: "anilist", SourceKey: "genre:action", TagID: i64(1), CreatedBy: admin}, f.saved[0])
	assert.Empty(t, f.queue, "taken off the review queue")
}

func TestMapSourceTagErrors(t *testing.T) {
	svc := NewTaxonomyService(seeded())

	_, err := svc.MapSourceTag(ctx, admin, "anilist", "genre:x", "nope")
	assert.ErrorIs(t, err, ErrNotFound)

	_, err = svc.MapSourceTag(ctx, admin, "", "genre:x", "action")
	assert.ErrorIs(t, err, ErrInvalid)

	_, err = svc.MapSourceTag(ctx, admin, "anilist", "", "action")
	assert.ErrorIs(t, err, ErrInvalid)

	_, err = svc.MapSourceTag(ctx, "", "anilist", "genre:x", "action")
	assert.ErrorIs(t, err, ErrInvalid, "an alias always records who made it")
}

func TestCreateTagFromSource(t *testing.T) {
	f := seeded()
	svc := NewTaxonomyService(f)

	change, err := svc.CreateTagFromSource(ctx, admin, "anilist", "tag:23", NewTag{
		Slug: "isekai", Name: "  Isekai ", Category: "theme", IsAdult: false, ParentSlug: str("action"), Description: str("  "),
	})
	require.NoError(t, err)
	assert.Equal(t, "isekai", change.Tag.Slug)
	assert.Equal(t, 7, change.Retagged)
	require.Len(t, f.saved, 1)
	nt := f.saved[0].NewTag
	require.NotNil(t, nt)
	assert.Equal(t, repo.TagWrite{Slug: "isekai", Name: "Isekai", Category: "theme", ParentID: i64(1)}, *nt,
		"name trimmed, blank description dropped, parent resolved")
	assert.Equal(t, admin, f.saved[0].CreatedBy)
}

func TestCreateTagFromSourceValidation(t *testing.T) {
	cases := []struct {
		name string
		tag  NewTag
		want error
	}{
		{"uppercase slug", NewTag{Slug: "Isekai", Name: "Isekai", Category: "theme"}, ErrInvalid},
		{"spaces in slug", NewTag{Slug: "slice of life", Name: "Slice of life", Category: "genre"}, ErrInvalid},
		{"double hyphen", NewTag{Slug: "slice--life", Name: "x", Category: "genre"}, ErrInvalid},
		{"trailing hyphen", NewTag{Slug: "slice-", Name: "x", Category: "genre"}, ErrInvalid},
		{"underscore", NewTag{Slug: "slice_of_life", Name: "x", Category: "genre"}, ErrInvalid},
		{"empty name", NewTag{Slug: "isekai", Name: " ", Category: "theme"}, ErrInvalid},
		{"bad category", NewTag{Slug: "isekai", Name: "Isekai", Category: "vibe"}, ErrInvalid},
		{"unknown parent", NewTag{Slug: "isekai", Name: "Isekai", Category: "theme", ParentSlug: str("nope")}, ErrNotFound},
		{"slug taken", NewTag{Slug: "romance", Name: "Romance", Category: "genre"}, ErrConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := seeded()
			_, err := NewTaxonomyService(f).CreateTagFromSource(ctx, admin, "anilist", "tag:23", tc.tag)
			assert.ErrorIs(t, err, tc.want)
		})
	}

	ok := []string{"isekai", "slice-of-life", "4-koma", "a"}
	for _, slug := range ok {
		_, err := NewTaxonomyService(seeded()).CreateTagFromSource(ctx, admin, "anilist", "tag:23", NewTag{Slug: slug, Name: "x", Category: "format"})
		assert.NoError(t, err, slug)
	}
}

func TestIgnoreSourceTag(t *testing.T) {
	f := seeded()
	f.queue[[2]string{"myanimelist", "anime:99"}] = true

	change, err := NewTaxonomyService(f).IgnoreSourceTag(ctx, admin, "myanimelist", "anime:99", str("award badge, not a tag"))
	require.NoError(t, err)
	assert.True(t, change.Ignored)
	assert.Nil(t, change.Tag)
	assert.Equal(t, 7, change.Retagged)
	assert.Equal(t, repo.AliasWrite{Source: "myanimelist", SourceKey: "anime:99", Ignored: true, CreatedBy: admin}, f.saved[0])
	assert.Empty(t, f.queue)
}

func TestRemapAlias(t *testing.T) {
	f := seeded()
	f.aliases[[2]string{"kitsu", "category:5"}] = &repo.Alias{Source: "kitsu", SourceKey: "category:5", TagID: i64(1), CreatedBy: "seed"}
	svc := NewTaxonomyService(f)

	change, err := svc.RemapAlias(ctx, admin, "kitsu", "category:5", str("romance"), false, nil)
	require.NoError(t, err)
	assert.Equal(t, "romance", change.Tag.Slug)
	assert.Equal(t, int64(4), *f.aliases[[2]string{"kitsu", "category:5"}].TagID)
	assert.Equal(t, admin, f.aliases[[2]string{"kitsu", "category:5"}].CreatedBy)

	change, err = svc.RemapAlias(ctx, admin, "kitsu", "category:5", nil, true, str("too vague"))
	require.NoError(t, err)
	assert.True(t, change.Ignored)
	assert.True(t, f.aliases[[2]string{"kitsu", "category:5"}].Ignored)

	_, err = svc.RemapAlias(ctx, admin, "kitsu", "category:5", str("romance"), true, nil)
	assert.ErrorIs(t, err, ErrInvalid, "both a tag and ignore")
	_, err = svc.RemapAlias(ctx, admin, "kitsu", "category:5", nil, false, nil)
	assert.ErrorIs(t, err, ErrInvalid, "neither")
	_, err = svc.RemapAlias(ctx, admin, "kitsu", "category:404", str("romance"), false, nil)
	assert.ErrorIs(t, err, ErrNotFound, "remap needs an alias to exist")
}

func TestUpdateTag(t *testing.T) {
	f := seeded()
	svc := NewTaxonomyService(f)

	tag, err := svc.UpdateTag(ctx, "romance", TagUpdate{
		Name: str("Romance "), Category: str("theme"), IsAdult: func() *bool { b := true; return &b }(),
		SetParent: true, ParentSlug: str("action"), SetDescription: true, Description: str("Love stories"),
	})
	require.NoError(t, err)
	assert.Equal(t, "Romance", tag.Name)
	assert.Equal(t, "theme", tag.Category)
	assert.True(t, tag.IsAdult)
	assert.Equal(t, int64(1), *tag.ParentID)
	assert.Equal(t, "Love stories", *tag.Description)

	// Nothing given: nothing changes.
	tag, err = svc.UpdateTag(ctx, "romance", TagUpdate{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), *tag.ParentID)

	// Given as null: cleared.
	tag, err = svc.UpdateTag(ctx, "romance", TagUpdate{SetParent: true, SetDescription: true})
	require.NoError(t, err)
	assert.Nil(t, tag.ParentID)
	assert.Nil(t, tag.Description)
}

func TestUpdateTagRefusesCycles(t *testing.T) {
	svc := NewTaxonomyService(seeded())

	_, err := svc.UpdateTag(ctx, "action", TagUpdate{SetParent: true, ParentSlug: str("action")})
	assert.ErrorIs(t, err, ErrInvalid, "its own parent")

	_, err = svc.UpdateTag(ctx, "action", TagUpdate{SetParent: true, ParentSlug: str("shounen-action")})
	assert.ErrorIs(t, err, ErrInvalid, "a child")

	_, err = svc.UpdateTag(ctx, "action", TagUpdate{SetParent: true, ParentSlug: str("battle")})
	assert.ErrorIs(t, err, ErrInvalid, "a grandchild")

	_, err = svc.UpdateTag(ctx, "battle", TagUpdate{SetParent: true, ParentSlug: str("romance")})
	assert.NoError(t, err, "moving under an unrelated tag is fine")
}

func TestUpdateTagValidation(t *testing.T) {
	svc := NewTaxonomyService(seeded())

	_, err := svc.UpdateTag(ctx, "nope", TagUpdate{})
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = svc.UpdateTag(ctx, "action", TagUpdate{Category: str("Genre")})
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = svc.UpdateTag(ctx, "action", TagUpdate{Name: str("")})
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = svc.UpdateTag(ctx, "action", TagUpdate{SetParent: true, ParentSlug: str("nope")})
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestPaging(t *testing.T) {
	f := seeded()
	svc := NewTaxonomyService(f)

	page, err := svc.ListUnmapped(ctx, " anilist ", "isek", 3, 20)
	require.NoError(t, err)
	assert.Equal(t, repo.UnmappedFilter{Source: "anilist", Search: "isek", Limit: 20, Offset: 40}, f.lastUF)
	assert.Equal(t, 31, page.Total)
	assert.Equal(t, 3, page.Page)

	tags, err := svc.ListTags(ctx, "", "", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, repo.TagFilter{Limit: DefaultPerPage, Offset: 0}, f.lastTF)
	assert.Equal(t, 1, tags.Page)
	assert.Len(t, tags.Items, 4)

	_, err = svc.ListTags(ctx, "", "", 1, 10_000)
	require.NoError(t, err)
	assert.Equal(t, MaxPerPage, f.lastTF.Limit)

	_, err = svc.ListTags(ctx, "", "nonsense", 1, 10)
	assert.ErrorIs(t, err, ErrInvalid)
}
