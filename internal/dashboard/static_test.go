package dashboard

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/web"
)

// Names and values in .details lists ran together when a later rule reset the
// name's right padding. Outside the stacked mobile layout, no rule after the
// one that sets the gap may use the padding shorthand on .details dt.
func TestDetailsKeepGapBetweenNameAndValue(t *testing.T) {
	t.Parallel()
	raw, err := web.FS.ReadFile("static/css/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	gap := regexp.MustCompile(`(?m)^\.details dt \{[^}]*padding-right: [1-9.]`).FindStringIndex(css)
	if gap == nil {
		t.Fatal("no rule sets a gap after .details dt")
	}
	for _, rule := range regexp.MustCompile(`(?m)^\.details dt\b[^{]*\{[^}]*\}`).FindAllString(css[gap[1]:], -1) {
		if strings.Contains(rule, "padding:") {
			t.Errorf("this rule removes the gap between names and values: %s", rule)
		}
	}
}

// The sidebar is sticky, so it is its own stacking context. Without a z-index
// the cards beside it are painted over its open project menu.
func TestSidebarMenusStackAboveThePage(t *testing.T) {
	t.Parallel()
	raw, err := web.FS.ReadFile("static/css/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\.sidebar \{[^}]*z-index: [1-9]`).Match(raw) {
		t.Error("the desktop .sidebar needs a z-index, or page cards cover its menus")
	}
}

// The bulk form's checkboxes are named "id", so in a browser form.id is those
// checkboxes and not the form's ID. Using it matched no rows: selecting issues
// did nothing and the bulk actions stayed disabled.
func TestBulkScriptReadsTheFormIDAttribute(t *testing.T) {
	t.Parallel()
	raw, err := web.FS.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(raw), "\n") {
		code, _, _ := strings.Cut(line, "//")
		if strings.Contains(code, "form.id") {
			t.Errorf("app.js:%d uses form.id; use form.getAttribute(\"id\")", i+1)
		}
	}
}

// Tables run to the edge of their card: the compact .card padding comes later
// in the file and once put them back inside it.
func TestTableCardsHaveNoPadding(t *testing.T) {
	raw, err := web.FS.ReadFile("static/css/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\n.card.table-wrap { padding: 0; }") {
		t.Error("table cards need a rule that outranks .card's padding")
	}
}
