package fs

import (
	"fmt"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func TestFilterReadableObjsPrivateSlice(t *testing.T) {
	user := &model.User{ID: 1}
	meta := &model.Meta{Path: "/child/hidden", ReadUsers: []uint{2}}
	hidden := &model.Object{Name: "hidden"}
	visible := &model.Object{Name: "visible"}
	original := []model.Obj{hidden, visible}
	merged := model.NewObjMerge().Merge(original)
	got, err := filterReadableObjs(merged, user, "/child", meta)
	if err != nil || len(got) != 1 || got[0] != visible || merged[1] != nil {
		t.Fatalf("got %v, %v; merged=%v", got, err, merged)
	}
	if original[0] != hidden || original[1] != visible {
		t.Fatal("modified the shared listing")
	}
	for _, input := range [][]model.Obj{nil, {}, {hidden}} {
		got, err := filterReadableObjs(input, user, "/child", meta)
		if err != nil || got != nil {
			t.Fatalf("expected nil result, got %v, %v", got, err)
		}
	}
	got, err = filterReadableObjs(original, nil, "/child", meta)
	if err != nil || len(got) != 2 {
		t.Fatalf("unrestricted files: %v, %v", got, err)
	}
}

func BenchmarkFilterReadableObjs(b *testing.B) {
	user := &model.User{ID: 1}
	for _, n := range []int{100, 1000, 10000} {
		objs := make([]model.Obj, n)
		for i := range objs {
			objs[i] = &model.Object{Name: fmt.Sprintf("test%d", i)}
		}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				result, err := filterReadableObjs(objs, user, "/bench", nil)
				if err != nil || len(result) != n {
					b.Fatal(len(result), err)
				}
			}
		})
	}
}
