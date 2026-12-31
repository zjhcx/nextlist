package static

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func TestCacheHTMLReplacesCompleteFile(t *testing.T) {
	previous := conf.DataDir
	conf.DataDir = t.TempDir()
	t.Cleanup(func() { conf.DataDir = previous })
	for _, content := range []string{"<html>first</html>", "<html>updated</html>"} {
		if err := cacheHTML("index.html", content); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(conf.DataDir, "cache", "web", "index.html"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != content {
			t.Fatalf("cached content = %q, want %q", got, content)
		}
	}
	entries, err := os.ReadDir(filepath.Join(conf.DataDir, "cache", "web"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temporary cache files remain: %v", entries)
	}
}

func TestRenderCustomizeFooter(t *testing.T) {
	if got := renderCustomizeFooter(""); got != "" {
		t.Fatalf("empty footer = %q, want empty", got)
	}
	if got := renderCustomizeFooter("   \n\t  "); got != "" {
		t.Fatalf("whitespace footer = %q, want empty", got)
	}
	content := `<a href="https://example.com">ICP 123456</a>`
	got := renderCustomizeFooter(content)
	want := `<footer class="custom-footer" style="position:relative;z-index:1;width:100%;padding:0 1rem 1rem;text-align:center;font-size:0.875rem;">` + content + `</footer>`
	if got != want {
		t.Fatalf("renderCustomizeFooter() = %q, want %q", got, want)
	}
}

func TestApplyCustomHTMLAndCacheFooter(t *testing.T) {
	previous := conf.DataDir
	conf.DataDir = t.TempDir()
	t.Cleanup(func() { conf.DataDir = previous })

	raw := `<html><head><!-- customize head --></head><body><div id="root"></div><!-- customize footer --><!-- customize body --></body></html>`
	footerHTML := renderCustomizeFooter(`<p>© 2026 NextList</p>`)
	got := applyCustomHTML(raw, `<style>body{}</style>`, footerHTML, `<script></script>`)
	want := `<html><head><style>body{}</style></head><body><div id="root"></div>` + footerHTML + `<script></script></body></html>`
	if got != want {
		t.Fatalf("applyCustomHTML() = %q, want %q", got, want)
	}

	if err := cacheHTML("footer.html", footerHTML); err != nil {
		t.Fatal(err)
	}
	cached, err := os.ReadFile(filepath.Join(conf.DataDir, "cache", "web", "footer.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(cached) != footerHTML {
		t.Fatalf("cached footer = %q, want %q", cached, footerHTML)
	}

	cleared := applyCustomHTML(raw, "", renderCustomizeFooter(""), "")
	if cleared != `<html><head></head><body><div id="root"></div></body></html>` {
		t.Fatalf("cleared HTML = %q, want empty placeholders removed", cleared)
	}
}

func TestApplyCustomHTMLOrderAndMissing(t *testing.T) {
	noMarkers := `<html><body>ok</body></html>`
	if got := applyCustomHTML(noMarkers, "H", "F", "B"); got != noMarkers {
		t.Fatalf("no markers = %q, want %q", got, noMarkers)
	}

	reversed := `<!-- customize body -->:<!-- customize footer -->:<!-- customize head -->`
	if got := applyCustomHTML(reversed, "H", "F", "B"); got != "B:F:H" {
		t.Fatalf("reversed = %q, want B:F:H", got)
	}

	partial := `<div><!-- customize footer --></div>`
	if got := applyCustomHTML(partial, "H", "<span>hi</span>", "B"); got != `<div><span>hi</span></div>` {
		t.Fatalf("partial = %q, want <div><span>hi</span></div>", got)
	}
}

func TestWriteWebCacheSkipsUnchanged(t *testing.T) {
	previousDir := conf.DataDir
	conf.DataDir = t.TempDir()
	t.Cleanup(func() {
		conf.DataDir = previousDir
		cacheWriteMu.Lock()
		lastCachedDir = ""
		clear(lastCachedFiles)
		cacheWriteMu.Unlock()
	})

	state1 := &renderedHTML{
		index:  `<html>index1</html>`,
		manage: `<html>manage1</html>`,
		footer: `<footer>f1</footer>`,
	}
	writeWebCache(state1)

	footerPath := filepath.Join(conf.DataDir, "cache", "web", "footer.html")
	info1, err := os.Stat(footerPath)
	if err != nil {
		t.Fatal(err)
	}

	// Update index only; footer.html must not be rewritten.
	state2 := &renderedHTML{
		index:  `<html>index2</html>`,
		manage: `<html>manage1</html>`,
		footer: `<footer>f1</footer>`,
	}
	writeWebCache(state2)

	info2, err := os.Stat(footerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info1.ModTime().Equal(info2.ModTime()) {
		t.Fatalf("unchanged footer.html was rewritten: %v -> %v", info1.ModTime(), info2.ModTime())
	}

	gotIndex, err := os.ReadFile(filepath.Join(conf.DataDir, "cache", "web", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotIndex) != state2.index {
		t.Fatalf("index.html = %q, want %q", gotIndex, state2.index)
	}
}
