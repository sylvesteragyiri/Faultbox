package feature

import (
	"net/http"
	"net/url"
	"regexp"
	"testing"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestGetStartedShownUntilFirstProject(t *testing.T) {
	t.Parallel()
	cfg := testutil.Config(t)
	cfg.PublicURL = "https://errors.example.com"
	a := testutil.NewAppWithConfig(t, cfg)
	a.LoginAdmin()

	body := a.Get("/").Body
	for _, want := range []string{
		"<h1>Get started</h1>",
		"composer config repositories.faultbox vcs", "composer require faultbox/laravel:dev-main",
		`href="/projects/new"`,
		"FAULTBOX_DSN=https://errors.example.com",
		"php artisan faultbox:test",
	} {
		if !contains(body, want) {
			t.Errorf("get started page is missing %q", want)
		}
	}
	// Empty metrics and charts would only push the steps down the page.
	for _, not := range []string{`class="stats"`, "Events per day", "Recent issues"} {
		if contains(body, not) {
			t.Errorf("get started page should not show %q", not)
		}
	}
	// .steps > li is a grid: content outside .step-body scatters into cells.
	items := regexp.MustCompile(`<li>\s*<div class="step-body">`).FindAllString(body, -1)
	if len(items) != 4 {
		t.Errorf("%d steps wrap their content in .step-body, want 4", len(items))
	}
	// Every Copy button must point at something on the page.
	for _, m := range regexp.MustCompile(`data-copy="#([^"]+)"`).FindAllStringSubmatch(body, -1) {
		if !contains(body, `id="`+m[1]+`"`) {
			t.Errorf("copy button targets missing #%s", m[1])
		}
	}

	_, page := a.CreateProject("Shop", "production")
	if !contains(page.Body, "php artisan faultbox:test") {
		t.Error("key page should say how to send a test event")
	}
	body = a.Get("/").Body
	if contains(body, "<h1>Get started</h1>") || !contains(body, `class="stats"`) {
		t.Error("the overview should replace the get started page once a project exists")
	}
	if contains(body, "Every project is disabled") {
		t.Error("disabled notice shown while a project is active")
	}
}

func TestOverviewWithOnlyDisabledProjects(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	a.CreateProject("Shop", "production")
	path := projectPath(t, a.Get("/projects").Body)
	resp := a.PostForm(path+"/status", url.Values{"status": {"disabled"}}, a.CSRF(path))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable project: status %d", resp.StatusCode)
	}

	body := a.Get("/").Body
	if !contains(body, "Every project is disabled") || !contains(body, `class="stats"`) {
		t.Error("overview should keep its data and say that every project is disabled")
	}
	if contains(body, "<h1>Get started</h1>") {
		t.Error("setup steps should not return when projects exist")
	}
}
