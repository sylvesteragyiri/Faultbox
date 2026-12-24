package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	hrefRe    = regexp.MustCompile(`(?:href|src)="([^"]+)"`)
	idRe      = regexp.MustCompile(`id="([^"]+)"`)
	settingRe = regexp.MustCompile(`FAULTBOX_[A-Z_]+`)

	// Read by compose.yaml, not by the server.
	composeOnly = []string{"FAULTBOX_HOST_PORT", "FAULTBOX_VERSION"}
)

func buildSite(t *testing.T) (dir string, pages map[string]string) {
	t.Helper()
	dir = t.TempDir()
	if err := build(".", dir); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	pages = map[string]string{}
	for _, f := range files {
		pages[filepath.Base(f)] = read(t, f)
	}
	return dir, pages
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEveryLinkWorks(t *testing.T) {
	dir, pages := buildSite(t)
	if len(pages) < 10 {
		t.Fatalf("only %d pages", len(pages))
	}
	for name, body := range pages {
		for _, m := range hrefRe.FindAllStringSubmatch(body, -1) {
			if strings.Contains(m[1], "://") {
				continue
			}
			// GitHub Pages serves the site under /Faultbox/.
			if strings.HasPrefix(m[1], "/") {
				t.Errorf("%s: %s isn't relative", name, m[1])
				continue
			}
			file, anchor, _ := strings.Cut(m[1], "#")
			if file == "" {
				file = name
			}
			if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
				t.Errorf("%s: broken link to %s", name, m[1])
				continue
			}
			if anchor != "" && !strings.Contains(pages[file], `id="`+anchor+`"`) {
				t.Errorf("%s: no heading for %s", name, m[1])
			}
		}
		seen := map[string]bool{}
		for _, m := range idRe.FindAllStringSubmatch(body, -1) {
			if seen[m[1]] {
				t.Errorf("%s: id %q is used twice", name, m[1])
			}
			seen[m[1]] = true
		}
	}
}

func TestEveryPageIsInTheMenu(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("content", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	nav := strings.Fields(read(t, filepath.Join("content", "nav.txt")))
	for _, f := range files {
		if slug := strings.TrimSuffix(filepath.Base(f), ".md"); !slices.Contains(nav, slug) {
			t.Errorf("%s isn't in nav.txt", f)
		}
	}
}

// The settings page must list exactly the settings the server reads.
func TestConfigurationListsEverySetting(t *testing.T) {
	code := read(t, filepath.Join("..", "internal", "config", "config.go"))
	docs := read(t, filepath.Join("content", "configuration.md"))
	for _, s := range settingRe.FindAllString(code, -1) {
		if !strings.Contains(docs, "`"+s+"`") {
			t.Errorf("configuration.md doesn't list %s", s)
		}
	}
	for _, s := range settingRe.FindAllString(docs, -1) {
		if !slices.Contains(composeOnly, s) && !strings.Contains(code, s) {
			t.Errorf("configuration.md lists %s, which the server doesn't read", s)
		}
	}
}

// Every server setting can be set in .env, without editing compose.yaml.
func TestComposePassesEverySetting(t *testing.T) {
	code := read(t, filepath.Join("..", "internal", "config", "config.go"))
	compose := read(t, filepath.Join("..", "compose.yaml"))
	for _, s := range settingRe.FindAllString(code, -1) {
		if !strings.Contains(compose, s+":") {
			t.Errorf("compose.yaml doesn't pass on %s", s)
		}
	}
}

// People copy the file from the page, so it must be the real one.
func TestInstallationShowsTheRealComposeFile(t *testing.T) {
	lf := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
	page := lf(read(t, filepath.Join("content", "installation.md")))
	if !strings.Contains(page, "```yaml\n"+lf(read(t, filepath.Join("..", "compose.yaml")))+"```\n") {
		t.Error("installation.md doesn't show the current compose.yaml")
	}
}

func TestRenderRejectsAPageWithoutTitle(t *testing.T) {
	if _, err := render("x", []byte("Just text.")); err == nil {
		t.Fatal("no error")
	}
}

func TestHTMLLink(t *testing.T) {
	for in, want := range map[string]string{
		"alerts.md":                "alerts.html",
		"alerts.md#webhooks":       "alerts.html#webhooks",
		"#here":                    "#here",
		"https://example.com/a.md": "https://example.com/a.md",
	} {
		if got := htmlLink(in); got != want {
			t.Errorf("htmlLink(%q) = %q, want %q", in, got, want)
		}
	}
}
