// Command site builds the public documentation as static HTML:
//
//	cd site && go run .   # then open site/public/index.html
//
// Pages are the Markdown files in content/, in the order of content/nav.txt.
// GitHub Actions builds and publishes them (.github/workflows/docs.yml). It is
// a module of its own, so the server never depends on the Markdown library.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

// Heading is an entry of a page's table of contents.
type Heading struct {
	ID, Text string
	Sub      []Heading
}

// Page is one documentation page.
type Page struct {
	Slug, Title, Description string
	Body                     template.HTML
	TOC                      []Heading
}

// File is the page's file name, which is also its relative URL.
func (p *Page) File() string { return p.Slug + ".html" }

// Section is a group of pages in the sidebar.
type Section struct {
	Title string
	Pages []*Page
}

func main() {
	out := flag.String("out", "public", "output directory")
	flag.Parse()
	if err := build(".", *out); err != nil {
		fmt.Fprintln(os.Stderr, "site:", err)
		os.Exit(1)
	}
	fmt.Println("Built", *out)
}

// build renders the site in root into out.
func build(root, out string) error {
	sections, err := load(filepath.Join(root, "content"))
	if err != nil {
		return err
	}
	tmpl, err := template.ParseFiles(filepath.Join(root, "theme", "page.html"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(out, "assets"), 0o755); err != nil {
		return err
	}

	var pages []*Page
	for _, s := range sections {
		pages = append(pages, s.Pages...)
	}
	type entry struct {
		Page string `json:"page"`
		Text string `json:"text"`
		URL  string `json:"url"`
	}
	var index []entry
	for i, p := range pages {
		data := struct {
			*Page
			Sections   []Section
			Prev, Next *Page
		}{Page: p, Sections: sections}
		if i > 0 {
			data.Prev = pages[i-1]
		}
		if i < len(pages)-1 {
			data.Next = pages[i+1]
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return fmt.Errorf("%s: %w", p.Slug, err)
		}
		if err := os.WriteFile(filepath.Join(out, p.File()), buf.Bytes(), 0o644); err != nil {
			return err
		}
		index = append(index, entry{p.Title, p.Title, p.File()})
		for _, h := range p.TOC {
			index = append(index, entry{p.Title, h.Text, p.File() + "#" + h.ID})
			for _, sub := range h.Sub {
				index = append(index, entry{p.Title, sub.Text, p.File() + "#" + sub.ID})
			}
		}
	}
	search, err := json.Marshal(index)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "assets", "search.json"), search, 0o644); err != nil {
		return err
	}

	// The dashboard's own font and icon, so there is one copy of each.
	static := filepath.Join(root, "..", "web", "static")
	for _, src := range []string{
		filepath.Join(root, "theme", "site.css"),
		filepath.Join(root, "theme", "site.js"),
		filepath.Join(root, "theme", "theme.js"),
		filepath.Join(static, "favicon.svg"),
		filepath.Join(static, "fonts", "instrument-sans-latin-wght.woff2"),
		filepath.Join(static, "fonts", "OFL.txt"),
	} {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, "assets", filepath.Base(src)), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// load reads nav.txt ("# Section" lines, then one page name a line) and the
// pages it lists.
func load(dir string) ([]Section, error) {
	nav, err := os.ReadFile(filepath.Join(dir, "nav.txt"))
	if err != nil {
		return nil, err
	}
	var sections []Section
	for line := range strings.Lines(string(nav)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if title, ok := strings.CutPrefix(line, "# "); ok {
			sections = append(sections, Section{Title: title})
			continue
		}
		if len(sections) == 0 {
			return nil, fmt.Errorf("nav.txt: %s comes before the first section", line)
		}
		src, err := os.ReadFile(filepath.Join(dir, line+".md"))
		if err != nil {
			return nil, err
		}
		p, err := render(line, src)
		if err != nil {
			return nil, fmt.Errorf("%s.md: %w", line, err)
		}
		s := &sections[len(sections)-1]
		s.Pages = append(s.Pages, p)
	}
	return sections, nil
}

var markdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	goldmark.WithRendererOptions(html.WithUnsafe()), // the pages are ours
)

// render converts one page. Its title is the "# " heading, its description
// the first paragraph, and its table of contents the "##" and "###" headings.
func render(slug string, src []byte) (*Page, error) {
	src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
	doc := markdown.Parser().Parse(text.NewReader(src))
	p := &Page{Slug: slug}
	err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			id, _ := n.AttributeString("id")
			idBytes, _ := id.([]byte)
			h := Heading{ID: string(idBytes), Text: plain(n, src)}
			switch {
			case n.Level == 1:
				p.Title = h.Text
			case n.Level == 2:
				p.TOC = append(p.TOC, h)
			case n.Level == 3 && len(p.TOC) > 0:
				last := &p.TOC[len(p.TOC)-1]
				last.Sub = append(last.Sub, h)
			}
		case *ast.Paragraph:
			if p.Description == "" {
				p.Description = plain(n, src)
			}
		case *ast.Link:
			n.Destination = []byte(htmlLink(string(n.Destination)))
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		return nil, err
	}
	if p.Title == "" {
		return nil, fmt.Errorf(`no "# " title`)
	}
	var buf bytes.Buffer
	if err := markdown.Renderer().Render(&buf, src, doc); err != nil {
		return nil, err
	}
	// Wide tables scroll by themselves, not the whole page.
	body := strings.ReplaceAll(buf.String(), "<table>", `<div class="table" tabindex="0"><table>`)
	body = strings.ReplaceAll(body, "</table>", "</table></div>")
	p.Body = template.HTML(body) //nolint:gosec // our own Markdown
	return p, nil
}

// htmlLink turns a link to another page's Markdown into one to its HTML.
func htmlLink(dest string) string {
	if strings.Contains(dest, "://") {
		return dest
	}
	file, anchor, found := strings.Cut(dest, "#")
	if name, ok := strings.CutSuffix(file, ".md"); ok {
		file = name + ".html"
	}
	if found {
		return file + "#" + anchor
	}
	return file
}

// plain is a node's text without markup.
func plain(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			b.Write(t.Segment.Value(src))
			if t.SoftLineBreak() {
				b.WriteByte(' ')
			}
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}
