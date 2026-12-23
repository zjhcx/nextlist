package handles

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/OpenListTeam/OpenList/v4/drivers/local"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupBackslashTraversalTest(t *testing.T, root string, permission int32) *model.User {
	t.Helper()
	database, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conf.Conf = conf.DefaultConfig(t.TempDir())
	db.Init(database)
	addition, err := utils.Json.MarshalToString(map[string]string{"root_folder_path": root})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.CreateStorage(context.Background(), model.Storage{
		Driver: "Local", MountPath: "/", Addition: addition,
	}); err != nil {
		t.Fatal(err)
	}
	return &model.User{
		Username: "restricted-user", BasePath: "/team/a", Role: model.GENERAL,
		Permission: permission,
	}
}

func prepareBackslashTraversalFs(t *testing.T) (root string, secretPath string) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "team", "a", "writable"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "team", "ab"), 0o700); err != nil {
		t.Fatal(err)
	}
	secretPath = filepath.Join(root, "team", "ab", "secret.txt")
	if err := os.WriteFile(secretPath, []byte("synthetic-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, secretPath
}

func invokeHandler(t *testing.T, user *model.User, payload any, handler app.HandlerFunc) *app.RequestContext {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	c := app.NewContext(0)
	c.Request.Header.SetMethod(http.MethodPost)
	c.Request.SetRequestURI("/api/fs/remove")
	c.Request.Header.SetContentTypeBytes([]byte("application/json"))
	c.Request.Header.SetContentLength(len(body))
	c.Request.SetBody(body)
	ctx := context.WithValue(context.Background(), conf.UserKey, user)
	handler(ctx, c)
	return c
}

func TestFsRemoveRejectsBackslashTraversal(t *testing.T) {
	root, secretPath := prepareBackslashTraversalFs(t)
	user := setupBackslashTraversalTest(t, root, 1<<3|1<<7)

	for _, name := range []string{"../../ab/secret.txt", `..\..\ab\secret.txt`} {
		c := invokeHandler(t, user, map[string]any{"dir": "/writable", "names": []string{name}}, FsRemove)
		if c.Response.StatusCode() != http.StatusOK || !strings.Contains(string(c.Response.Body()), `"code":403`) {
			t.Fatalf("payload %q: got status=%d body=%s, want 403", name, c.Response.StatusCode(), string(c.Response.Body()))
		}
		if _, err := os.Stat(secretPath); err != nil {
			t.Fatalf("payload %q deleted sibling file: %v", name, err)
		}
	}
}

func TestFsMoveRejectsBackslashTraversal(t *testing.T) {
	root, secretPath := prepareBackslashTraversalFs(t)
	user := setupBackslashTraversalTest(t, root, 1<<3|1<<5)

	c := invokeHandler(t, user, map[string]any{
		"src_dir": "/writable", "dst_dir": "/", "names": []string{`..\..\ab\secret.txt`},
	}, FsMove)
	if c.Response.StatusCode() != http.StatusOK || !strings.Contains(string(c.Response.Body()), `"code":403`) {
		t.Fatalf("got status=%d body=%s, want 403", c.Response.StatusCode(), string(c.Response.Body()))
	}
	if _, err := os.Stat(secretPath); err != nil {
		t.Fatalf("backslash traversal moved sibling file: %v", err)
	}
}

func TestFsCopyRejectsBackslashTraversal(t *testing.T) {
	root, secretPath := prepareBackslashTraversalFs(t)
	user := setupBackslashTraversalTest(t, root, 1<<3|1<<6)

	c := invokeHandler(t, user, map[string]any{
		"src_dir": "/writable", "dst_dir": "/", "names": []string{`..\..\ab\secret.txt`},
	}, FsCopy)
	if c.Response.StatusCode() != http.StatusOK || !strings.Contains(string(c.Response.Body()), `"code":403`) {
		t.Fatalf("got status=%d body=%s, want 403", c.Response.StatusCode(), string(c.Response.Body()))
	}
	if _, err := os.Stat(secretPath); err != nil {
		t.Fatalf("backslash traversal affected sibling file: %v", err)
	}
}
