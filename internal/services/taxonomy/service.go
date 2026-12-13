// Package taxonomy is the admin's tag review: the canonical tags, the aliases
// mapping each source's tags onto them, and the queue of source tags no
// alias covers yet. Every alias change re-derives the tags of the titles
// that carry the source tag (retag_source_key) in the same transaction.
package taxonomy

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	repo "github.com/weeb-vip/scraper-api/internal/db/repositories/taxonomy"
	"github.com/weeb-vip/scraper-api/internal/logger"
	"go.uber.org/zap"
)

var (
	// ErrInvalid: the input breaks a rule (slug format, category, cycle...).
	ErrInvalid = errors.New("invalid")
	// ErrNotFound: no such tag or alias.
	ErrNotFound = errors.New("not found")
	// ErrConflict: the slug is taken.
	ErrConflict = errors.New("conflict")
)

// Categories are the values tag_category_check allows.
var Categories = []string{"genre", "theme", "demographic", "setting", "content", "format"}

const (
	DefaultPerPage = 50
	MaxPerPage     = 200

	maxSlug      = 100
	maxName      = 100
	maxSource    = 40
	maxSourceKey = 200
)

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

type Tag = repo.Tag
type Alias = repo.Alias
type Unmapped = repo.Unmapped

type TagPage struct {
	Items   []Tag
	Total   int
	Page    int
	PerPage int
}

type UnmappedPage struct {
	Items   []Unmapped
	Total   int
	Page    int
	PerPage int
}

// NewTag is a tag to create.
type NewTag struct {
	Slug        string
	Name        string
	Category    string
	IsAdult     bool
	ParentSlug  *string
	Description *string
}

// TagUpdate changes a tag. Nil fields are unchanged; Set* fields say whether
// ParentSlug/Description were given, and nil with Set clears them.
type TagUpdate struct {
	Name           *string
	Category       *string
	IsAdult        *bool
	SetParent      bool
	ParentSlug     *string
	SetDescription bool
	Description    *string
}

// AliasChange is what an alias write did.
type AliasChange struct {
	Source    string
	SourceKey string
	// Tag is the tag the alias points at now; nil when ignored.
	Tag      *Tag
	Ignored  bool
	Retagged int
}

type TaxonomyServiceImpl interface {
	ListTags(ctx context.Context, search, category string, page, perPage int) (*TagPage, error)
	// GetTag returns ErrNotFound when no tag has the slug.
	GetTag(ctx context.Context, slug string) (*Tag, error)
	Aliases(ctx context.Context, tagID int64) ([]Alias, error)
	ListUnmapped(ctx context.Context, source, search string, page, perPage int) (*UnmappedPage, error)
	UnmappedSources(ctx context.Context) ([]string, error)

	// The alias writes. by is the admin, recorded as tag_alias.created_by.
	MapSourceTag(ctx context.Context, by, source, key, tagSlug string) (*AliasChange, error)
	CreateTagFromSource(ctx context.Context, by, source, key string, tag NewTag) (*AliasChange, error)
	IgnoreSourceTag(ctx context.Context, by, source, key string, note *string) (*AliasChange, error)
	// RemapAlias changes an alias that exists: to tagSlug, or ignored when
	// ignore is true. Exactly one of the two.
	RemapAlias(ctx context.Context, by, source, key string, tagSlug *string, ignore bool, note *string) (*AliasChange, error)

	UpdateTag(ctx context.Context, slug string, u TagUpdate) (*Tag, error)
}

type TaxonomyService struct {
	repo repo.TaxonomyRepositoryImpl
}

func NewTaxonomyService(r repo.TaxonomyRepositoryImpl) TaxonomyServiceImpl {
	return &TaxonomyService{repo: r}
}

func invalid(format string, args ...interface{}) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// paging turns a 1-based page and a page size into limit/offset, with
// defaults for missing or silly values.
func paging(page, perPage int) (int, int, int) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = DefaultPerPage
	}
	if perPage > MaxPerPage {
		perPage = MaxPerPage
	}
	return page, perPage, (page - 1) * perPage
}

func validCategory(c string) bool {
	for _, v := range Categories {
		if c == v {
			return true
		}
	}
	return false
}

func validateSlug(slug string) error {
	if len(slug) > maxSlug || !slugPattern.MatchString(slug) {
		return invalid("slug %q must be lowercase kebab-case (a-z, 0-9 and single hyphens), at most %d characters", slug, maxSlug)
	}
	return nil
}

func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxName {
		return "", invalid("name must be 1 to %d characters", maxName)
	}
	return name, nil
}

func validateCategory(c string) error {
	if !validCategory(c) {
		return invalid("category %q must be one of %s", c, strings.Join(Categories, ", "))
	}
	return nil
}

func validateSourceTag(source, key string) error {
	if source == "" || len(source) > maxSource {
		return invalid("source must be 1 to %d characters", maxSource)
	}
	if key == "" || len(key) > maxSourceKey {
		return invalid("sourceKey must be 1 to %d characters", maxSourceKey)
	}
	return nil
}

func trimmedOrNil(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	if v == "" {
		return nil
	}
	return &v
}

func notFound(err error, what string) error {
	if errors.Is(err, repo.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return err
}

func (s *TaxonomyService) ListTags(ctx context.Context, search, category string, page, perPage int) (*TagPage, error) {
	category = strings.TrimSpace(category)
	if category != "" {
		if err := validateCategory(category); err != nil {
			return nil, err
		}
	}
	page, perPage, offset := paging(page, perPage)
	items, total, err := s.repo.ListTags(ctx, repo.TagFilter{Search: search, Category: category, Limit: perPage, Offset: offset})
	if err != nil {
		return nil, err
	}
	return &TagPage{Items: items, Total: total, Page: page, PerPage: perPage}, nil
}

func (s *TaxonomyService) GetTag(ctx context.Context, slug string) (*Tag, error) {
	tag, err := s.repo.GetTag(ctx, strings.TrimSpace(slug))
	if err != nil {
		return nil, notFound(err, fmt.Sprintf("no tag %q", slug))
	}
	return tag, nil
}

func (s *TaxonomyService) Aliases(ctx context.Context, tagID int64) ([]Alias, error) {
	return s.repo.Aliases(ctx, tagID)
}

func (s *TaxonomyService) ListUnmapped(ctx context.Context, source, search string, page, perPage int) (*UnmappedPage, error) {
	page, perPage, offset := paging(page, perPage)
	items, total, err := s.repo.ListUnmapped(ctx, repo.UnmappedFilter{
		Source: strings.TrimSpace(source), Search: search, Limit: perPage, Offset: offset,
	})
	if err != nil {
		return nil, err
	}
	return &UnmappedPage{Items: items, Total: total, Page: page, PerPage: perPage}, nil
}

func (s *TaxonomyService) UnmappedSources(ctx context.Context) ([]string, error) {
	return s.repo.UnmappedSources(ctx)
}

// save writes the alias and reads back the tag it points at, so the answer
// carries the tag's new title count.
func (s *TaxonomyService) save(ctx context.Context, w repo.AliasWrite, slug string) (*AliasChange, error) {
	if strings.TrimSpace(w.CreatedBy) == "" {
		return nil, invalid("no admin identity on the request")
	}
	res, err := s.repo.SaveAlias(ctx, w)
	if errors.Is(err, repo.ErrSlugTaken) {
		return nil, fmt.Errorf("%w: a tag with slug %q exists; map to it instead", ErrConflict, slug)
	}
	if err != nil {
		return nil, err
	}
	change := &AliasChange{Source: w.Source, SourceKey: w.SourceKey, Ignored: w.Ignored, Retagged: res.Retagged}
	if res.TagID != nil {
		tag, err := s.repo.GetTag(ctx, slug)
		if err != nil {
			return nil, err
		}
		change.Tag = tag
	}
	logger.FromCtx(ctx).Info("tag alias saved",
		zap.String("source", w.Source), zap.String("key", w.SourceKey), zap.String("tag", slug),
		zap.Bool("ignored", w.Ignored), zap.Int("retagged", res.Retagged), zap.String("by", w.CreatedBy))
	return change, nil
}

func (s *TaxonomyService) MapSourceTag(ctx context.Context, by, source, key, tagSlug string) (*AliasChange, error) {
	if err := validateSourceTag(source, key); err != nil {
		return nil, err
	}
	tag, err := s.GetTag(ctx, tagSlug)
	if err != nil {
		return nil, err
	}
	return s.save(ctx, repo.AliasWrite{Source: source, SourceKey: key, TagID: &tag.ID, CreatedBy: by}, tag.Slug)
}

func (s *TaxonomyService) CreateTagFromSource(ctx context.Context, by, source, key string, t NewTag) (*AliasChange, error) {
	if err := validateSourceTag(source, key); err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(t.Slug)
	if err := validateSlug(slug); err != nil {
		return nil, err
	}
	name, err := validateName(t.Name)
	if err != nil {
		return nil, err
	}
	category := strings.TrimSpace(t.Category)
	if err := validateCategory(category); err != nil {
		return nil, err
	}
	w := &repo.TagWrite{Slug: slug, Name: name, Category: category, IsAdult: t.IsAdult, Description: trimmedOrNil(t.Description)}
	if parent := trimmedOrNil(t.ParentSlug); parent != nil {
		// A new tag has no children, so any existing parent is fine.
		p, err := s.GetTag(ctx, *parent)
		if err != nil {
			return nil, err
		}
		w.ParentID = &p.ID
	}
	return s.save(ctx, repo.AliasWrite{Source: source, SourceKey: key, CreatedBy: by, NewTag: w}, slug)
}

func (s *TaxonomyService) IgnoreSourceTag(ctx context.Context, by, source, key string, note *string) (*AliasChange, error) {
	if err := validateSourceTag(source, key); err != nil {
		return nil, err
	}
	s.logNote(ctx, by, source, key, note)
	return s.save(ctx, repo.AliasWrite{Source: source, SourceKey: key, Ignored: true, CreatedBy: by}, "")
}

func (s *TaxonomyService) RemapAlias(ctx context.Context, by, source, key string, tagSlug *string, ignore bool, note *string) (*AliasChange, error) {
	if err := validateSourceTag(source, key); err != nil {
		return nil, err
	}
	tagSlug = trimmedOrNil(tagSlug)
	if (tagSlug == nil) == !ignore {
		return nil, invalid("give exactly one of tagSlug and ignore: true")
	}
	if _, err := s.repo.GetAlias(ctx, source, key); err != nil {
		return nil, notFound(err, fmt.Sprintf("no alias for %s %q", source, key))
	}
	if ignore {
		s.logNote(ctx, by, source, key, note)
		return s.save(ctx, repo.AliasWrite{Source: source, SourceKey: key, Ignored: true, CreatedBy: by}, "")
	}
	return s.MapSourceTag(ctx, by, source, key, *tagSlug)
}

// logNote records why a tag was ignored. tag_alias has no column for it yet,
// so it goes to the log with who and what.
func (s *TaxonomyService) logNote(ctx context.Context, by, source, key string, note *string) {
	if n := trimmedOrNil(note); n != nil {
		logger.FromCtx(ctx).Info("source tag ignored",
			zap.String("source", source), zap.String("key", key), zap.String("note", *n), zap.String("by", by))
	}
}

func (s *TaxonomyService) UpdateTag(ctx context.Context, slug string, u TagUpdate) (*Tag, error) {
	tag, err := s.GetTag(ctx, slug)
	if err != nil {
		return nil, err
	}
	w := repo.TagWrite{
		Slug: tag.Slug, Name: tag.Name, Category: tag.Category,
		Description: tag.Description, IsAdult: tag.IsAdult, ParentID: tag.ParentID,
	}
	if u.Name != nil {
		if w.Name, err = validateName(*u.Name); err != nil {
			return nil, err
		}
	}
	if u.Category != nil {
		w.Category = strings.TrimSpace(*u.Category)
		if err := validateCategory(w.Category); err != nil {
			return nil, err
		}
	}
	if u.IsAdult != nil {
		w.IsAdult = *u.IsAdult
	}
	if u.SetDescription {
		w.Description = trimmedOrNil(u.Description)
	}
	if u.SetParent {
		w.ParentID = nil
		if parent := trimmedOrNil(u.ParentSlug); parent != nil {
			if w.ParentID, err = s.parentFor(ctx, tag, *parent); err != nil {
				return nil, err
			}
		}
	}
	if err := s.repo.UpdateTag(ctx, tag.ID, w); err != nil {
		return nil, notFound(err, fmt.Sprintf("no tag %q", slug))
	}
	return s.GetTag(ctx, tag.Slug)
}

// parentFor resolves parentSlug as tag's new parent, refusing the tag itself
// and any of its descendants (whose ancestors include tag).
func (s *TaxonomyService) parentFor(ctx context.Context, tag *Tag, parentSlug string) (*int64, error) {
	parent, err := s.GetTag(ctx, parentSlug)
	if err != nil {
		return nil, err
	}
	if parent.ID == tag.ID {
		return nil, invalid("a tag cannot be its own parent")
	}
	above, err := s.repo.Ancestors(ctx, parent.ID)
	if err != nil {
		return nil, err
	}
	for _, id := range above {
		if id == tag.ID {
			return nil, invalid("%q is below %q; making it the parent would make a cycle", parent.Slug, tag.Slug)
		}
	}
	return &parent.ID, nil
}
