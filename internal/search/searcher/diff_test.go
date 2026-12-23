package searcher

import (
	"slices"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func TestDiffNames(t *testing.T) {
	indexed := []string{"gone", "a", "A", "gone", "b"}
	objs := []model.Obj{&model.Object{Name: "a"}, &model.Object{Name: "new"}, &model.Object{Name: "b"}, &model.Object{Name: "new"}}
	removed, added := DiffNames(indexed, objs)
	if !slices.Equal(removed, []string{"gone", "A", "gone"}) || !slices.Equal(added, []model.Obj{objs[1], objs[3]}) {
		t.Fatalf("unexpected index diff: removed %v added %v", removed, added)
	}
}
