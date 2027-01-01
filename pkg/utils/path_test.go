package utils

import (
	"net/url"
	stdpath "path"
	"reflect"
	"strings"
	"testing"
)

func TestEncodePath(t *testing.T) {
	t.Log(EncodePath("http://localhost:5244/d/123#.png"))
}

func TestFixAndCleanPath(t *testing.T) {
	refFix := func(p string) string {
		p = strings.ReplaceAll(p, "\\", "/")
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		return stdpath.Clean(p)
	}
	cases := []string{
		"",
		"/",
		".",
		"..",
		"/.",
		"/..",
		"/...",
		".././",
		"../../.../",
		"x//\\y/",
		".././.x/.y/.//..x../..y..",
		"/a/b/c.txt",
		"/a/b/",
		"/a//b",
		"/a/./b",
		"/a/../b",
		"/a/.",
		"/a/..",
		"/.hidden/.config",
		"/..a/b../.c.",
		"\\windows\\path\\file.mp4",
	}
	for _, input := range cases {
		got := FixAndCleanPath(input)
		want := refFix(input)
		if got != want {
			t.Fatalf("FixAndCleanPath(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestIsSubPathAndEncodePath(t *testing.T) {
	if !IsSubPath("/", "/a/b") || !IsSubPath("/a", "/a/b") || !IsSubPath("/a/b", "/a/b") {
		t.Fatal("expected IsSubPath true")
	}
	if IsSubPath("/a", "/ab") || IsSubPath("/a/b", "/a") {
		t.Fatal("expected IsSubPath false")
	}
	for _, p := range []string{"/storage/movies/video_01.mp4", "/storage/new folder/文件#1?.mp4"} {
		seg := strings.Split(p, "/")
		for i := range seg {
			seg[i] = url.PathEscape(seg[i])
		}
		want := strings.Join(seg, "/")
		if got := EncodePath(p, true); got != want {
			t.Fatalf("EncodePath(%q, true) = %q, want %q", p, got, want)
		}
	}
}

func BenchmarkFixAndCleanPathClean(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = FixAndCleanPath("/storage/movies/2026/episode_01.mp4")
	}
}

func BenchmarkIsSubPath(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = IsSubPath("/storage/movies", "/storage/movies/2026/episode_01.mp4")
	}
}

func TestGetPathHierarchy(t *testing.T) {
	testCases := map[string][]string{
		"":                                    {"/"},
		"/":                                   {"/"},
		"/home":                               {"/", "/home"},
		"/home/user":                          {"/", "/home", "/home/user"},
		"/home/user/documents":                {"/", "/home", "/home/user", "/home/user/documents"},
		"/home/user/documents/files/test.txt": {"/", "/home", "/home/user", "/home/user/documents", "/home/user/documents/files", "/home/user/documents/files/test.txt"},
		"home":                                {"/", "/home"},
		"home/user":                           {"/", "/home", "/home/user"},
		"./home/":                             {"/", "/home"},
		"..//home//user/../././":              {"/", "/home"},
		"/home///user///documents///":         {"/", "/home", "/home/user", "/home/user/documents"},
		"/home/user with spaces/doc":          {"/", "/home", "/home/user with spaces", "/home/user with spaces/doc"},
		"/home/user@domain.com/files":         {"/", "/home", "/home/user@domain.com", "/home/user@domain.com/files"},
		"/home/.hidden/.config":               {"/", "/home", "/home/.hidden", "/home/.hidden/.config"},
	}

	for input, expected := range testCases {
		t.Run(input, func(t *testing.T) {
			result := GetPathHierarchy(input)
			if !reflect.DeepEqual(result, expected) {
				t.Errorf("GetPathHierarchy(%q) = %v, want %v", input, result, expected)
			}
		})
	}
}
