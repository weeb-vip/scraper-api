package scrape_progress

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
)

func sp(s string) *string { return &s }

func TestRecounts(t *testing.T) {
	before := map[string]placement{
		// A placeholder: its item.queued had not come yet.
		"cast:4":  {path: "cast:4"},
		"anime:5": {parent: "season:w", path: "season:w/anime:5", depth: 1},
		"anime:6": {parent: "season:w", path: "season:w/anime:6", depth: 1, problem: true},
	}
	changed := []*ScrapeRunItem{
		{ID: "cast:4", ParentID: sp("anime:4"), Path: "season:w/anime:4/cast:4", Depth: 2, State: StateOK},
		{ID: "anime:5", ParentID: sp("season:w"), Path: "season:w/anime:5", Depth: 1, State: StateFailed},
		{ID: "anime:6", ParentID: sp("season:w"), Path: "season:w/anime:6", Depth: 1, State: StateRetrying},
		{ID: "manga:1", Path: "manga:1", State: StateQueued},
	}
	ids, moves := Recounts(before, changed)
	sort.Strings(ids)
	assert.Equal(t, []string{"anime:4", "manga:1", "season:w"}, ids,
		"cast:4's new parent and ancestors, anime:5's ancestors, the new item; anime:6 is still a problem")
	assert.Equal(t, []Move{{From: "cast:4", To: "season:w/anime:4/cast:4", Depth: 2}}, moves)

	assert.Equal(t, []string{"a", "b"}, Ancestors("a/b/c"))
	assert.Empty(t, Ancestors("a"))
}

func TestEverySortEndsInTheID(t *testing.T) {
	for name, order := range Sorts {
		assert.Regexp(t, `i\.id$`, order, name)
	}
	assert.Equal(t, Sorts[DefaultSort], orderBy("nonsense"))
}
