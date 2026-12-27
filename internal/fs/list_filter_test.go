package fs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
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

func TestFilterReadableObjsDirectoryOverride(t *testing.T) {
	d, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	oldConf := conf.Conf
	conf.Conf = conf.DefaultConfig(t.TempDir())
	t.Cleanup(func() { conf.Conf = oldConf })
	db.Init(d)
	t.Cleanup(db.Close)
	parent := &model.Meta{Path: "/parent", ReadUsers: []uint{1}, ReadUsersSub: true}
	child := &model.Meta{Path: "/parent/private", ReadUsers: []uint{2}}
	for _, meta := range []*model.Meta{parent, child} {
		if err := op.CreateMeta(meta); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := op.DeleteMetaById(meta.ID); err != nil {
				t.Error(err)
			}
		})
	}
	objs := make([]model.Obj, 513)
	objs[0] = &model.Object{Name: "private", IsFolder: true}
	for i := 1; i < len(objs); i++ {
		objs[i] = &model.Object{Name: fmt.Sprint(i)}
	}
	for _, tc := range []struct {
		user *model.User
		want []model.Obj
	}{{nil, objs}, {&model.User{ID: 1}, objs[1:]}, {&model.User{ID: 2}, objs[:1]}} {
		got, err := filterReadableObjs(slices.Clone(objs), tc.user, parent.Path, parent)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("expected %d objects in order, got %d, %v", len(tc.want), len(got), err)
		}
	}
}

func BenchmarkFilterReadableObjs(b *testing.B) {
	user := &model.User{ID: 1}
	for _, n := range []int{100, 1000, 10000} {
		objs := make([]model.Obj, n)
		for i := range objs {
			objs[i] = &model.Object{Name: fmt.Sprintf("test%d", i)}
		}
		b.Run(fmt.Sprintf("allowed/%d", n), func(b *testing.B) {
			meta := &model.Meta{Path: "/bench", ReadUsers: []uint{2, 3, 1}, ReadUsersSub: true}
			b.ReportAllocs()
			for b.Loop() {
				result, err := filterReadableObjs(objs, user, "/bench", meta)
				if err != nil || len(result) != n {
					b.Fatal(len(result), err)
				}
			}
		})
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
