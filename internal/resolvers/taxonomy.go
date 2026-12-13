package resolvers

import (
	"context"
	"errors"
	"strconv"

	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/weeb-vip/scraper-api/graph/model"
	"github.com/weeb-vip/scraper-api/http/handlers/requestinfo"
	"github.com/weeb-vip/scraper-api/internal/services/taxonomy"
)

// Error codes the tag review answers with, beside @hasRole's UNAUTHORIZED
// and FORBIDDEN.
const (
	CodeBadInput = "BAD_USER_INPUT"
	CodeNotFound = "NOT_FOUND"
	CodeConflict = "CONFLICT"
)

// taxonomyError gives the service's errors a code the panel can act on.
func taxonomyError(err error) error {
	code := ""
	switch {
	case errors.Is(err, taxonomy.ErrInvalid):
		code = CodeBadInput
	case errors.Is(err, taxonomy.ErrNotFound):
		code = CodeNotFound
	case errors.Is(err, taxonomy.ErrConflict):
		code = CodeConflict
	default:
		return err
	}
	return &gqlerror.Error{Message: err.Error(), Extensions: map[string]interface{}{"code": code}}
}

// adminID is the signed-in admin, as the gateway forwards it (x-user-id).
// @hasRole has already refused requests without one.
func adminID(ctx context.Context) string {
	if id := requestinfo.FromContext(ctx).UserID; id != nil {
		return *id
	}
	return ""
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func TagToModel(t *taxonomy.Tag) *model.TaxonomyTag {
	if t == nil {
		return nil
	}
	return &model.TaxonomyTag{
		ID:          strconv.FormatInt(t.ID, 10),
		Slug:        t.Slug,
		Name:        t.Name,
		Category:    t.Category,
		Description: t.Description,
		IsAdult:     t.IsAdult,
		ParentSlug:  t.ParentSlug,
		AliasCount:  t.AliasCount,
		TitleCount:  t.TitleCount,
		CreatedAt:   t.CreatedAt,
		UpdatedAt:   t.UpdatedAt,
	}
}

func aliasChangeToModel(c *taxonomy.AliasChange) *model.TagAliasChange {
	return &model.TagAliasChange{
		Source:         c.Source,
		SourceKey:      c.SourceKey,
		Tag:            TagToModel(c.Tag),
		Ignored:        c.Ignored,
		RetaggedTitles: c.Retagged,
	}
}

func TaxonomyTags(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, search, category *string, page, perPage *int) (*model.TagPage, error) {
	res, err := svc.ListTags(ctx, deref(search), deref(category), deref(page), deref(perPage))
	if err != nil {
		return nil, taxonomyError(err)
	}
	items := make([]*model.TaxonomyTag, 0, len(res.Items))
	for i := range res.Items {
		items = append(items, TagToModel(&res.Items[i]))
	}
	return &model.TagPage{Items: items, Total: res.Total, Page: res.Page, PerPage: res.PerPage}, nil
}

// TaxonomyTag is null, not an error, when there is no such tag.
func TaxonomyTag(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, slug string) (*model.TaxonomyTag, error) {
	tag, err := svc.GetTag(ctx, slug)
	if errors.Is(err, taxonomy.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, taxonomyError(err)
	}
	return TagToModel(tag), nil
}

func TagAliases(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, tag *model.TaxonomyTag) ([]*model.TagAlias, error) {
	id, err := strconv.ParseInt(tag.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	aliases, err := svc.Aliases(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]*model.TagAlias, 0, len(aliases))
	for _, a := range aliases {
		out = append(out, &model.TagAlias{
			Source:     a.Source,
			SourceKey:  a.SourceKey,
			TagSlug:    a.TagSlug,
			Ignored:    a.Ignored,
			CreatedBy:  a.CreatedBy,
			TitleCount: a.TitleCount,
			CreatedAt:  a.CreatedAt,
			UpdatedAt:  a.UpdatedAt,
		})
	}
	return out, nil
}

func UnmappedTags(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, source, search *string, page, perPage *int) (*model.UnmappedTagPage, error) {
	res, err := svc.ListUnmapped(ctx, deref(source), deref(search), deref(page), deref(perPage))
	if err != nil {
		return nil, taxonomyError(err)
	}
	items := make([]*model.UnmappedTag, 0, len(res.Items))
	for _, u := range res.Items {
		item := &model.UnmappedTag{
			Source:    u.Source,
			SourceKey: u.SourceKey,
			Name:      u.Name,
			FirstSeen: u.FirstSeen,
			LastSeen:  u.LastSeen,
			SeenCount: u.SeenCount,
		}
		if u.ExampleKind != nil && u.ExampleID != nil {
			item.Example = &model.TagExampleMedia{ID: *u.ExampleID, Kind: *u.ExampleKind, Title: u.ExampleTitle}
		}
		items = append(items, item)
	}
	return &model.UnmappedTagPage{Items: items, Total: res.Total, Page: res.Page, PerPage: res.PerPage}, nil
}

func UnmappedTagSources(ctx context.Context, svc taxonomy.TaxonomyServiceImpl) ([]string, error) {
	sources, err := svc.UnmappedSources(ctx)
	if sources == nil {
		sources = []string{}
	}
	return sources, err
}

func aliasChange(c *taxonomy.AliasChange, err error) (*model.TagAliasChange, error) {
	if err != nil {
		return nil, taxonomyError(err)
	}
	return aliasChangeToModel(c), nil
}

func MapSourceTag(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, source, key, tagSlug string) (*model.TagAliasChange, error) {
	return aliasChange(svc.MapSourceTag(ctx, adminID(ctx), source, key, tagSlug))
}

func CreateTagFromSource(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, source, key string, in model.CreateTagInput) (*model.TagAliasChange, error) {
	return aliasChange(svc.CreateTagFromSource(ctx, adminID(ctx), source, key, taxonomy.NewTag{
		Slug:        in.Slug,
		Name:        in.Name,
		Category:    in.Category,
		IsAdult:     deref(in.IsAdult),
		ParentSlug:  in.ParentSlug,
		Description: in.Description,
	}))
}

func IgnoreSourceTag(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, source, key string, note *string) (*model.TagAliasChange, error) {
	return aliasChange(svc.IgnoreSourceTag(ctx, adminID(ctx), source, key, note))
}

func RemapAlias(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, source, key string, tagSlug *string, ignore *bool, note *string) (*model.TagAliasChange, error) {
	return aliasChange(svc.RemapAlias(ctx, adminID(ctx), source, key, tagSlug, deref(ignore), note))
}

func UpdateTag(ctx context.Context, svc taxonomy.TaxonomyServiceImpl, slug string, in model.UpdateTagInput) (*model.TaxonomyTag, error) {
	parent, setParent := in.ParentSlug.ValueOK()
	desc, setDesc := in.Description.ValueOK()
	tag, err := svc.UpdateTag(ctx, slug, taxonomy.TagUpdate{
		Name:           in.Name,
		Category:       in.Category,
		IsAdult:        in.IsAdult,
		SetParent:      setParent,
		ParentSlug:     parent,
		SetDescription: setDesc,
		Description:    desc,
	})
	if err != nil {
		return nil, taxonomyError(err)
	}
	return TagToModel(tag), nil
}
