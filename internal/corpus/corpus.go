// Package corpus loads a built static site (any generator's HTML output, e.g. Astro's dist/)
// and splits each page into sections at its headings, so Bellwether can search the site and
// cite the section it used. A site of a few hundred pages fits an in-memory BM25 index; Searcher is the seam
// where uBixCollie can replace it.
package corpus

import (
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// Section is one heading's worth of a page.
type Section struct {
	ID string // id the model passes back to read_section: "s<n>". Deliberately not URL-like,
	//                  because the model copies URL-like ids into links.
	URL     string // site-relative link, with an anchor when the page has one
	Page    string // page title
	Heading string
	Text    string
}

// Page is one page of the site, for listing it (llms.txt).
type Page struct {
	Path        string // "/ubixvault/"
	Title       string
	Description string // the page's meta description
}

// Hit is a search result.
type Hit struct {
	Section *Section
	Score   float64
}

// Searcher is what the bot needs from a retrieval backend.
type Searcher interface {
	Search(query string, k int) []Hit
	Get(id string) (*Section, bool)
	HasPath(path string) bool
	HasAnchor(path, id string) bool // whether path is a page with an element of that id
}

// Corpus is the in-memory index.
type Corpus struct {
	Sections []*Section
	Pages    []Page // in load order: by path
	byID     map[string]*Section
	paths    map[string]bool
	anchors  map[string]map[string]bool // page path → element ids on it
	tf       []map[string]int
	lens     []int
	df       map[string]int
	avgLen   float64
}

// Load reads every index.html under dir. Redirect stubs (meta refresh) and the 404 page are skipped.
// Load reads every .html file under dir. titleSuffix (e.g. " | uBixSys") is cut from page
// titles, so answers and llms.txt show the page's own name.
func Load(dir, titleSuffix string) (*Corpus, error) {
	c := &Corpus{byID: map[string]*Section{}, paths: map[string]bool{}, anchors: map[string]map[string]bool{}, df: map[string]int{}}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".html") {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if rel == "404.html" || rel == "ask/index.html" { // the chat page itself is not documentation
			return nil
		}
		urlPath := "/" + strings.TrimSuffix(strings.TrimSuffix(rel, "index.html"), ".html")
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), `http-equiv="refresh"`) {
			return nil
		}
		secs, ids, page, err := parsePage(urlPath, string(raw), titleSuffix)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		c.paths[urlPath] = true
		c.anchors[urlPath] = ids
		c.Pages = append(c.Pages, page)
		for _, s := range secs {
			c.add(s)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(c.Sections) == 0 {
		return nil, fmt.Errorf("no pages found under %s", dir)
	}
	total := 0
	for _, l := range c.lens {
		total += l
	}
	c.avgLen = float64(total) / float64(len(c.lens))
	return c, nil
}

func (c *Corpus) add(s *Section) {
	s.ID = fmt.Sprintf("s%d", len(c.Sections)+1)
	c.Sections = append(c.Sections, s)
	c.byID[s.ID] = s
	// Heading, page title and the page's path count extra: they say what the section is about.
	path, _, _ := strings.Cut(s.URL, "#")
	about := s.Heading + " " + s.Page + " " + path
	toks := Tokens(s.Text + " " + about + " " + about)
	tf := map[string]int{}
	for _, t := range toks {
		tf[t]++
	}
	for t := range tf {
		c.df[t]++
	}
	c.tf = append(c.tf, tf)
	c.lens = append(c.lens, len(toks))
}

// Get returns a section by id.
func (c *Corpus) Get(id string) (*Section, bool) {
	s, ok := c.byID[id]
	return s, ok
}

// HasPath reports whether a site path ("/ubixvault/") is a real page.
func (c *Corpus) HasPath(p string) bool {
	return c.paths[pagePath(p)]
}

// HasAnchor reports whether the page at p has an element with that id, so "/ubixcore/#install"
// can be told apart from a made-up "/ubixcore/#4".
func (c *Corpus) HasAnchor(p, id string) bool {
	return c.anchors[pagePath(p)][id]
}

func pagePath(p string) string {
	if !strings.HasSuffix(p, "/") && !strings.Contains(p, ".") {
		p += "/"
	}
	return p
}

// Search ranks sections by BM25.
func (c *Corpus) Search(query string, k int) []Hit {
	const k1, b = 1.2, 0.75
	n := float64(len(c.Sections))
	q := Tokens(query)
	var hits []Hit
	for i, s := range c.Sections {
		score := 0.0
		for _, t := range q {
			f := float64(c.tf[i][t])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(c.df[t])+0.5)/(float64(c.df[t])+0.5))
			score += idf * f * (k1 + 1) / (f + k1*(1-b+b*float64(c.lens[i])/c.avgLen))
		}
		if score > 0 {
			hits = append(hits, Hit{s, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits
}

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be by can do does for from how i in is it its me my of on or so that the this to what when where which who why will with you your") {
		stop[w] = true
	}
}

// Tokens lowercases and splits on anything that is not a letter or digit, dropping stop words.
func Tokens(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := f[:0]
	for _, t := range f {
		if !stop[t] {
			out = append(out, stem(t))
		}
	}
	return out
}

// stem folds the common English endings, so "scoped", "scopes" and "scope" match.
func stem(t string) string {
	if len(t) <= 4 {
		return t
	}
	for _, suf := range []string{"ing", "ed", "es", "s", "e"} {
		if strings.HasSuffix(t, suf) && len(t)-len(suf) >= 3 {
			return t[:len(t)-len(suf)]
		}
	}
	return t
}

// ---- HTML → sections ----

var skipTags = map[string]bool{"script": true, "style": true, "svg": true, "noscript": true, "nav": true, "footer": true, "button": true, "form": true, "template": true}
var blockTags = map[string]bool{"p": true, "li": true, "pre": true, "td": true, "th": true, "dt": true, "dd": true, "blockquote": true, "figcaption": true}

type builder struct {
	path, title string
	anchor      string // id of the innermost <section>/<article> seen so far
	cur         *Section
	curAnchor   string
	lines       []string
	out         []*Section
}

func parsePage(urlPath, raw, titleSuffix string) ([]*Section, map[string]bool, Page, error) {
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return nil, nil, Page{}, err
	}
	page := Page{Path: urlPath}
	ids := map[string]bool{}
	var collect func(*html.Node)
	collect = func(n *html.Node) {
		if id := attr(n, "id"); id != "" {
			ids[id] = true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(doc)
	b := &builder{path: urlPath}
	if t := find(doc, "title"); t != nil {
		b.title = clean(text(t))
		if i := strings.Index(b.title, " — "); i > 0 {
			b.title = b.title[:i]
		}
		if titleSuffix != "" {
			b.title = strings.TrimSuffix(b.title, titleSuffix)
		}
	}
	body := find(doc, "body")
	if body == nil {
		return nil, nil, Page{}, fmt.Errorf("no body")
	}
	b.cur = &Section{Heading: b.title}
	b.walk(body)
	b.flush()
	page.Title = b.title
	page.Description = metaDescription(doc)
	return b.out, ids, page, nil
}

func (b *builder) walk(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case html.TextNode:
			if t := clean(c.Data); t != "" {
				b.lines = append(b.lines, t)
			}
		case html.ElementNode:
			tag := c.Data
			if skipTags[tag] || (tag == "header" && hasClass(c, "site-header")) || tag == "aside" {
				continue
			}
			switch {
			case tag == "h1" || tag == "h2" || tag == "h3":
				b.flush()
				anchor := b.anchor
				if id := attr(c, "id"); id != "" {
					anchor = id
				}
				b.cur, b.curAnchor = &Section{Heading: clean(text(c))}, anchor
			case tag == "pre":
				b.lines = append(b.lines, "```\n"+strings.TrimRight(text(c), "\n")+"\n```")
			case blockTags[tag]:
				if t := clean(text(c)); t != "" {
					if tag == "li" {
						t = "- " + t
					}
					b.lines = append(b.lines, t)
				}
			default:
				// A section's id applies only to the headings inside it.
				prev := b.anchor
				if id := attr(c, "id"); id != "" && (tag == "section" || tag == "article") {
					b.anchor = id
				}
				b.walk(c)
				b.anchor = prev
			}
		}
	}
}

func (b *builder) flush() {
	body := strings.TrimSpace(strings.Join(b.lines, "\n"))
	b.lines = nil
	if b.cur == nil || (body == "" && b.cur.Heading == "") || len(body) < 40 {
		return
	}
	s := b.cur
	s.Page, s.Text = b.title, body
	s.URL = b.path
	if b.curAnchor != "" && b.curAnchor != "top" {
		s.URL += "#" + b.curAnchor
	}
	b.out = append(b.out, s)
	b.cur = nil
}

func metaDescription(n *html.Node) string {
	if n.Type == html.ElementNode && n.Data == "meta" && attr(n, "name") == "description" {
		return clean(attr(n, "content"))
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if d := metaDescription(c); d != "" {
			return d
		}
	}
	return ""
}

func find(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := find(c, tag); f != nil {
			return f
		}
	}
	return nil
}

func text(n *html.Node) string {
	var sb strings.Builder
	var rec func(*html.Node)
	rec = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && skipTags[n.Data] {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			rec(c)
		}
	}
	rec(n)
	return sb.String()
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

func attr(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, cls string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == cls {
			return true
		}
	}
	return false
}
