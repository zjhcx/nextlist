package handles

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/sign"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

type countHashObj struct {
	model.Obj
	calls int
}

func (o *countHashObj) GetHash() utils.HashInfo {
	o.calls++
	return o.Obj.GetHash()
}

func TestToObjsResp(t *testing.T) {
	if toObjsResp(nil, "/", false) != nil || toObjsResp([]model.Obj{}, "/", false) != nil {
		t.Fatal("empty HTTP content and related fields must serialize as null")
	}
	for _, tc := range []struct {
		hash utils.HashInfo
		want string
	}{
		{utils.HashInfo{}, "null"},
		{utils.NewHashInfo(nil, ""), "{}"},
		{utils.NewHashInfo(utils.MD5, "abc"), `{"md5":"abc"}`},
	} {
		obj := &countHashObj{Obj: &model.Object{Name: "dir", IsFolder: true, HashInfo: tc.hash}}
		c := app.NewContext(0)
		common.SuccessResp(c, FsListResp{Content: toObjsResp([]model.Obj{obj}, "/", false)})
		var resp struct {
			Data struct {
				Content []struct {
					Text  string          `json:"hashinfo"`
					Hash  json.RawMessage `json:"hash_info"`
					Mount json.RawMessage `json:"mount_details"`
				} `json:"content"`
			} `json:"data"`
		}
		if err := json.Unmarshal(c.Response.Body(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Data.Content) != 1 || obj.calls != 1 {
			t.Fatalf("unexpected response %s, GetHash called %d times", c.Response.Body(), obj.calls)
		}
		got := resp.Data.Content[0]
		if got.Text != tc.want || string(got.Hash) != tc.want || got.Mount != nil {
			t.Fatalf("unexpected JSON for hash %s: %s", tc.want, c.Response.Body())
		}
	}
}

func TestObjRespVisibility(t *testing.T) {
	details := &model.StorageDetails{}
	obj := &model.ObjStorageDetails{Obj: &model.ObjThumb{
		Object:    model.Object{Name: "dir", IsFolder: true},
		Thumbnail: model.Thumbnail{Thumbnail: "thumb"},
	}, StorageDetails: details}
	if got := fsObjResp(obj, "/", false); got.Thumb != "thumb" || got.MountDetails != details {
		t.Fatalf("unexpected filesystem metadata: %#v", got)
	}
	if got := sharedObjResp(obj); got.Thumb != "thumb" || got.MountDetails != nil || got.Sign != "" {
		t.Fatalf("unexpected share metadata: %#v", got)
	}
	if got := baseObjResp(obj); got.Thumb != "" || got.MountDetails != nil || got.Sign != "" {
		t.Fatalf("unexpected archive metadata: %#v", got)
	}
}

func BenchmarkToObjsResp(b *testing.B) {
	for _, n := range []int{0, 100, 1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			objs := make([]model.Obj, n)
			for i := range objs {
				objs[i] = &model.Object{Name: strconv.Itoa(i), IsFolder: true, HashInfo: utils.NewHashInfo(utils.MD5, "abc")}
			}
			b.ReportAllocs()
			for b.Loop() {
				toObjsResp(objs, "/", false)
			}
		})
	}
}

func BenchmarkToObjsRespSignedFiles(b *testing.B) {
	op.Cache.SetSetting(conf.Token, &model.SettingItem{Key: conf.Token, Value: "bench-token"})
	op.Cache.SetSetting(conf.LinkExpiration, &model.SettingItem{Key: conf.LinkExpiration, Value: "0"})
	op.Cache.SetSetting(conf.SignAll, &model.SettingItem{Key: conf.SignAll, Value: "false"})
	conf.SlicesMap[conf.VideoTypes] = []string{"mp4", "mkv", "avi", "mov", "webm"}
	conf.RebuildTypeMaps()
	sign.Instance()
	for _, n := range []int{100, 1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			objs := make([]model.Obj, n)
			for i := range objs {
				objs[i] = &model.Object{
					Name:     "video_" + strconv.Itoa(i) + ".MP4",
					Size:     1024 * 1024,
					IsFolder: false,
					HashInfo: utils.NewHashInfo(utils.MD5, "d41d8cd98f00b204e9800998ecf8427e"),
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				toObjsResp(objs, "/movies/2026", true)
			}
		})
	}
}

func TestGetReadme(t *testing.T) {
	tests := []struct {
		name   string
		meta   *model.Meta
		path   string
		want   string
		reason string
	}{
		{
			name:   "nil meta",
			meta:   nil,
			path:   "/any",
			want:   "",
			reason: "nil meta should return empty",
		},
		{
			name: "exact path match with RSub=false",
			meta: &model.Meta{
				Path:   "/folder",
				Readme: "Welcome",
				RSub:   false,
			},
			path:   "/folder",
			want:   "Welcome",
			reason: "exact path should show readme",
		},
		{
			name: "sub path with RSub=true",
			meta: &model.Meta{
				Path:   "/folder",
				Readme: "Welcome",
				RSub:   true,
			},
			path:   "/folder/subfolder",
			want:   "Welcome",
			reason: "sub path with RSub=true should show readme",
		},
		{
			name: "sub path with RSub=false",
			meta: &model.Meta{
				Path:   "/folder",
				Readme: "Welcome",
				RSub:   false,
			},
			path:   "/folder/subfolder",
			want:   "",
			reason: "sub path with RSub=false should not show readme",
		},
		{
			name: "non-sub path with RSub=true (BEHAVIOR CHANGE - BUG FIX)",
			meta: &model.Meta{
				Path:   "/folder",
				Readme: "Welcome",
				RSub:   true,
			},
			path:   "/other",
			want:   "",
			reason: "non-sub path should not show readme even with RSub=true (fixed bug)",
		},
		{
			name: "root readme applies to all with RSub=true",
			meta: &model.Meta{
				Path:   "/",
				Readme: "Global Info",
				RSub:   true,
			},
			path:   "/any/path",
			want:   "Global Info",
			reason: "root readme with RSub=true should apply to all paths",
		},
		{
			name: "empty readme",
			meta: &model.Meta{
				Path:   "/folder",
				Readme: "",
				RSub:   true,
			},
			path:   "/folder",
			want:   "",
			reason: "empty readme should return empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getReadme(tt.meta, tt.path)
			if got != tt.want {
				t.Errorf("getReadme() = %q, want %q\nReason: %s",
					got, tt.want, tt.reason)
			}
		})
	}
}

func TestGetHeader(t *testing.T) {
	tests := []struct {
		name   string
		meta   *model.Meta
		path   string
		want   string
		reason string
	}{
		{
			name:   "nil meta",
			meta:   nil,
			path:   "/any",
			want:   "",
			reason: "nil meta should return empty",
		},
		{
			name: "exact path match with HeaderSub=false",
			meta: &model.Meta{
				Path:      "/folder",
				Header:    "Custom Header",
				HeaderSub: false,
			},
			path:   "/folder",
			want:   "Custom Header",
			reason: "exact path should show header",
		},
		{
			name: "sub path with HeaderSub=true",
			meta: &model.Meta{
				Path:      "/folder",
				Header:    "Custom Header",
				HeaderSub: true,
			},
			path:   "/folder/subfolder",
			want:   "Custom Header",
			reason: "sub path with HeaderSub=true should show header",
		},
		{
			name: "sub path with HeaderSub=false",
			meta: &model.Meta{
				Path:      "/folder",
				Header:    "Custom Header",
				HeaderSub: false,
			},
			path:   "/folder/subfolder",
			want:   "",
			reason: "sub path with HeaderSub=false should not show header",
		},
		{
			name: "non-sub path with HeaderSub=true (BEHAVIOR CHANGE - BUG FIX)",
			meta: &model.Meta{
				Path:      "/folder",
				Header:    "Custom Header",
				HeaderSub: true,
			},
			path:   "/other",
			want:   "",
			reason: "non-sub path should not show header even with HeaderSub=true (fixed bug)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getHeader(tt.meta, tt.path)
			if got != tt.want {
				t.Errorf("getHeader() = %q, want %q\nReason: %s",
					got, tt.want, tt.reason)
			}
		})
	}
}

func TestIsEncrypt(t *testing.T) {
	tests := []struct {
		name   string
		meta   *model.Meta
		path   string
		want   bool
		reason string
	}{
		{
			name:   "nil meta",
			meta:   nil,
			path:   "/any",
			want:   false,
			reason: "nil meta should not be encrypted",
		},
		{
			name: "empty password",
			meta: &model.Meta{
				Path:     "/folder",
				Password: "",
			},
			path:   "/folder",
			want:   false,
			reason: "empty password should not be encrypted",
		},
		{
			name: "exact path match with PSub=false",
			meta: &model.Meta{
				Path:     "/folder",
				Password: "secret",
				PSub:     false,
			},
			path:   "/folder",
			want:   true,
			reason: "exact path with password should be encrypted",
		},
		{
			name: "sub path with PSub=true",
			meta: &model.Meta{
				Path:     "/folder",
				Password: "secret",
				PSub:     true,
			},
			path:   "/folder/subfolder",
			want:   true,
			reason: "sub path with PSub=true should be encrypted",
		},
		{
			name: "sub path with PSub=false",
			meta: &model.Meta{
				Path:     "/folder",
				Password: "secret",
				PSub:     false,
			},
			path:   "/folder/subfolder",
			want:   false,
			reason: "sub path with PSub=false should not be encrypted",
		},
		{
			name: "non-sub path with PSub=true",
			meta: &model.Meta{
				Path:     "/folder",
				Password: "secret",
				PSub:     true,
			},
			path:   "/other",
			want:   false,
			reason: "non-sub path should not be encrypted even with PSub=true",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isEncrypt(tt.meta, tt.path)
			if got != tt.want {
				t.Errorf("isEncrypt() = %v, want %v\nReason: %s",
					got, tt.want, tt.reason)
			}
		})
	}
}

func TestFsListReportsProvider(t *testing.T) {
	root, _ := prepareBackslashTraversalFs(t)
	for _, tt := range []struct {
		name       string
		permission int32
	}{
		{name: "read only", permission: 0},
		{name: "write content", permission: 1 << 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			user := setupBackslashTraversalTest(t, root, tt.permission)
			c := invokeHandler(t, user, map[string]any{"path": "/"}, FsListSplit)
			var resp struct {
				Code int        `json:"code"`
				Data FsListResp `json:"data"`
			}
			if err := json.Unmarshal(c.Response.Body(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Code != 200 || resp.Data.Provider != "Local" {
				t.Fatalf("got code=%d provider=%q, want 200 and Local; body=%s", resp.Code, resp.Data.Provider, string(c.Response.Body()))
			}
		})
	}
}
