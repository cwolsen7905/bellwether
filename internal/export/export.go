// Package export writes the site as text for other programs: llms.txt (an index of every page)
// and llms-full.txt (every section of every page, with its link and its code blocks). They are
// generated from the built HTML with the same splitter Bellwether answers from, so a program
// reading them sees exactly what Bellwether sees, and nothing has to be written twice.
package export

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ubixsys/ubixbellwether/internal/config"
	"github.com/ubixsys/ubixbellwether/internal/corpus"
)

// groupOf is the index of the first group whose prefix matches, or len(groups) for "Pages".
func groupOf(cfg *config.Config, path string) int {
	for i, g := range cfg.Export.Groups {
		if strings.HasPrefix(path, g.Prefix) {
			return i
		}
	}
	return len(cfg.Export.Groups)
}

func groupName(cfg *config.Config, i int) string {
	if i < len(cfg.Export.Groups) {
		return cfg.Export.Groups[i].Name
	}
	return "Pages"
}

func intro(cfg *config.Config) string {
	if cfg.Export.Intro != "" {
		return cfg.Export.Intro
	}
	if cfg.Site.About != "" {
		return cfg.Site.About
	}
	return "The documentation site of " + cfg.Site.Name + "."
}

// ordered returns the pages grouped in index order, by path within a group, home page first.
func ordered(c *corpus.Corpus, cfg *config.Config) []corpus.Page {
	pages := append([]corpus.Page(nil), c.Pages...)
	sort.SliceStable(pages, func(i, j int) bool {
		a, b := pages[i].Path, pages[j].Path
		if (a == "/") != (b == "/") {
			return a == "/"
		}
		if ga, gb := groupOf(cfg, a), groupOf(cfg, b); ga != gb {
			return ga < gb
		}
		return a < b
	})
	return pages
}

// LLMsTxt is the index, in the llms.txt format: a title, a summary, then one link per page.
func LLMsTxt(c *corpus.Corpus, cfg *config.Config) string {
	base := cfg.URL()
	var b strings.Builder
	b.WriteString("# " + cfg.Site.Name + "\n\n> " + intro(cfg) + "\n\n")
	b.WriteString("Every page's full text, split at its headings with code blocks kept, is in " + base + "/llms-full.txt.")
	if cfg.Export.Note != "" {
		b.WriteString(" " + strings.TrimSpace(cfg.Export.Note))
	}
	b.WriteString("\n")
	cur := -1
	for _, p := range ordered(c, cfg) {
		if p.Path == "/" {
			continue
		}
		if g := groupOf(cfg, p.Path); g != cur {
			cur = g
			b.WriteString("\n## " + groupName(cfg, g) + "\n\n")
		}
		fmt.Fprintf(&b, "- [%s](%s%s)", p.Title, base, p.Path)
		if p.Description != "" {
			b.WriteString(": " + p.Description)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// LLMsFull is every section of every page, in index order.
func LLMsFull(c *corpus.Corpus, cfg *config.Config) string {
	base := cfg.URL()
	byPage := map[string][]*corpus.Section{}
	for _, s := range c.Sections {
		path, _, _ := strings.Cut(s.URL, "#")
		byPage[path] = append(byPage[path], s)
	}
	var b strings.Builder
	b.WriteString("# " + cfg.Site.Name + ": the full site as text\n\n> " + intro(cfg) + "\n\n")
	b.WriteString("Generated from the pages deployed at " + base + ". Each page starts with a level-1 heading and its address; each section has its own link. The index is " + base + "/llms.txt.\n")
	for _, p := range ordered(c, cfg) {
		secs := byPage[p.Path]
		if len(secs) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n---\n\n# %s\n\nURL: %s%s\n", p.Title, base, p.Path)
		if p.Description != "" {
			b.WriteString("\n" + p.Description + "\n")
		}
		for _, s := range secs {
			if s.Heading != "" && s.Heading != p.Title {
				fmt.Fprintf(&b, "\n## %s\n\n", s.Heading)
			} else {
				b.WriteString("\n")
			}
			if strings.Contains(s.URL, "#") {
				fmt.Fprintf(&b, "Link: %s%s\n\n", base, s.URL)
			}
			b.WriteString(s.Text + "\n")
		}
	}
	return b.String()
}
