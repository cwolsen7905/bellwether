package bot

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/ubixsys/ubixbellwether/internal/config"
	"github.com/ubixsys/ubixbellwether/internal/corpus"
)

var (
	mdLink  = regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\s]+)\)`)
	bareURL = regexp.MustCompile(`(^|[\s(])(https?://[^\s)<>]+)`)
)

// CheckLinks keeps a link only when it goes to a real page of this site, to a repository the
// config lists, or to a home page the config allows. Any other link keeps its label and loses its target, so a
// made-up URL never reaches the visitor as something to click. A link to a real page of this
// site with a made-up #section keeps the page and loses the #section.
func CheckLinks(text string, c corpus.Searcher, cfg *config.Config) string {
	text = mdLink.ReplaceAllStringFunc(text, func(m string) string {
		p := mdLink.FindStringSubmatch(m)
		if Allowed(p[2], c, cfg) {
			return "[" + p[1] + "](" + sitePath(p[2], cfg) + ")"
		}
		if page, ok := withoutBadAnchor(p[2], c, cfg); ok {
			return "[" + p[1] + "](" + sitePath(page, cfg) + ")"
		}
		return p[1]
	})
	return bareURL.ReplaceAllStringFunc(text, func(m string) string {
		p := bareURL.FindStringSubmatch(m)
		u := strings.TrimRight(p[2], ".,;:!?")
		if Allowed(u, c, cfg) {
			return m
		}
		if page, ok := withoutBadAnchor(u, c, cfg); ok {
			return p[1] + page + p[2][len(u):]
		}
		return p[1] + "(link removed)" + p[2][len(u):]
	})
}

// sitePath writes a link to this site as a path: "https://www.example.com/x/" becomes "/x/", and
// an empty "#" is dropped. The page is the same; one form keeps links on the site the visitor is
// using (www or not) and lets the eval match them. Other links are returned unchanged.
func sitePath(raw string, cfg *config.Config) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Host != "" && !cfg.SiteHost(u.Host)) || (u.Host == "" && u.Scheme != "") {
		return raw
	}
	out := u.EscapedPath()
	if out == "" {
		out = "/"
	}
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.EscapedFragment()
	}
	return out
}

// withoutBadAnchor returns raw without its #fragment, when that makes it an allowed link.
func withoutBadAnchor(raw string, c corpus.Searcher, cfg *config.Config) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment == "" {
		return "", false
	}
	u.Fragment, u.RawFragment = "", ""
	page := u.String()
	return page, Allowed(page, c, cfg)
}

// sitePageOK reports whether a path (and its #fragment, if any) exists on this site. Paths the
// config lists (redirects and the like) may be linked, without a fragment.
func sitePageOK(u *url.URL, c corpus.Searcher, cfg *config.Config) bool {
	if slices.Contains(cfg.Links.Paths, u.Path) {
		return u.Fragment == ""
	}
	if u.Path == "" || u.Path == "/" {
		return u.Fragment == "" || c.HasAnchor("/", u.Fragment)
	}
	return c.HasPath(u.Path) && (u.Fragment == "" || c.HasAnchor(u.Path, u.Fragment))
}

// Allowed reports whether a link target is safe to show.
func Allowed(raw string, c corpus.Searcher, cfg *config.Config) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch {
	case u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "/"):
		return sitePageOK(u, c, cfg)
	case (u.Scheme == "https" || u.Scheme == cfg.Scheme()) && cfg.SiteHost(u.Host):
		return sitePageOK(u, c, cfg)
	case u.Scheme == "https" && homeOnly(cfg, u.Host):
		return u.Path == "" || u.Path == "/"
	case u.Scheme == "https" && u.Host == "github.com" && cfg.GitHub.Owner != "":
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if !strings.EqualFold(parts[0], cfg.GitHub.Owner) {
			return false
		}
		return len(parts) == 1 || cfg.HasRepo(parts[1])
	}
	return false
}

// homeOnly reports whether host is a site the config allows linking at its home page.
func homeOnly(cfg *config.Config, host string) bool {
	for _, h := range cfg.Links.Home {
		if strings.EqualFold(h, host) {
			return true
		}
	}
	return false
}
