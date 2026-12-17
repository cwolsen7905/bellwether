// Package config holds everything about the site Bellwether serves: its name and address,
// the instructions the model gets, the GitHub repositories an issue may be drafted for, the
// extra links it may show, and how llms.txt groups the pages. Nothing site-specific lives in
// the code.
package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"

	"go.yaml.in/yaml/v3"
)

//go:embed default_prompt.md
var defaultPrompt string

type Config struct {
	Site      Site      `yaml:"site"`
	Assistant Assistant `yaml:"assistant"`
	GitHub    GitHub    `yaml:"github"`
	Links     Links     `yaml:"links"`
	Export    Export    `yaml:"export"`
}

type Site struct {
	Name        string   `yaml:"name"`         // "uBixSys"
	URL         string   `yaml:"url"`          // canonical address, "https://docs.example.com"
	Aliases     []string `yaml:"aliases"`      // other hosts that serve the same site, "example.com"
	About       string   `yaml:"about"`        // one sentence on what the site covers
	TitleSuffix string   `yaml:"title_suffix"` // cut from page titles, " | uBixSys"
}

type Assistant struct {
	// Prompt is the system prompt, read from PromptFile (relative to the config file) or
	// given inline. It is a text/template over this Config. Empty: a built-in, general one.
	Prompt     string `yaml:"prompt"`
	PromptFile string `yaml:"prompt_file"`
	// Fallback is the reply when the model gives none. Markdown; site links must exist.
	Fallback string `yaml:"fallback"`
	// SearchHint describes the site to the model in the search tool, and ExampleQuery shows
	// it a good query.
	SearchHint   string `yaml:"search_hint"`
	ExampleQuery string `yaml:"example_query"`
}

type GitHub struct {
	Owner string            `yaml:"owner"` // "ubixsys"
	Repos map[string]string `yaml:"repos"` // name: what it is (issues may be drafted for these)
}

type Links struct {
	// Home lists sites that may be linked at their home page only (e.g. the maker's site).
	Home []string `yaml:"home"`
	// Paths lists paths on this site that are not pages but may be linked (e.g. a redirect).
	Paths []string `yaml:"paths"`
}

type Export struct {
	Intro  string  `yaml:"intro"`  // the summary line under the title of llms.txt
	Note   string  `yaml:"note"`   // an extra sentence after the pointer to llms-full.txt
	Groups []Group `yaml:"groups"` // first match wins; pages matching none go under "Pages"
}

type Group struct {
	Name   string `yaml:"name"`
	Prefix string `yaml:"prefix"` // path prefix, "/manual/guides/"
}

// Load reads a config file and checks it.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.Assistant.PromptFile != "" {
		p := c.Assistant.PromptFile
		if !filepath.IsAbs(p) {
			p = filepath.Join(filepath.Dir(path), p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("%s: prompt_file: %w", path, err)
		}
		c.Assistant.Prompt = string(b)
	}
	return c, c.check()
}

// Parse reads a config from YAML without checking it.
func Parse(raw []byte) (*Config, error) {
	c := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, err
	}
	if len(c.GitHub.Repos) > 0 { // GitHub names are case-insensitive; the model's need not match
		repos := make(map[string]string, len(c.GitHub.Repos))
		for name, what := range c.GitHub.Repos {
			repos[strings.ToLower(name)] = what
		}
		c.GitHub.Repos = repos
	}
	return c, nil
}

func (c *Config) check() error {
	var errs []error
	if c.Site.Name == "" {
		errs = append(errs, errors.New("site.name is required"))
	}
	u, err := url.Parse(c.Site.URL)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || strings.Trim(u.Path, "/") != "" {
		errs = append(errs, errors.New("site.url must be the site's address, e.g. https://docs.example.com"))
	}
	if c.Assistant.Prompt != "" && c.Assistant.PromptFile == "" && strings.TrimSpace(c.Assistant.Prompt) == "" {
		errs = append(errs, errors.New("assistant.prompt is blank"))
	}
	if len(c.GitHub.Repos) > 0 && c.GitHub.Owner == "" {
		errs = append(errs, errors.New("github.owner is required when github.repos is set"))
	}
	if _, err := c.SystemPrompt(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// URL is the site's address without a trailing slash.
func (c *Config) URL() string { return strings.TrimRight(c.Site.URL, "/") }

// Host is the site's canonical host.
func (c *Config) Host() string {
	u, _ := url.Parse(c.Site.URL)
	return u.Host
}

// Scheme is the site's scheme, "https" or (for a local test site) "http".
func (c *Config) Scheme() string {
	u, _ := url.Parse(c.Site.URL)
	return u.Scheme
}

// SiteHost reports whether host serves this site.
func (c *Config) SiteHost(host string) bool {
	if strings.EqualFold(host, c.Host()) {
		return true
	}
	for _, a := range c.Site.Aliases {
		if strings.EqualFold(host, a) {
			return true
		}
	}
	return false
}

// HasRepo reports whether issues may be drafted for, and links made to, a repository.
func (c *Config) HasRepo(name string) bool {
	_, ok := c.GitHub.Repos[strings.ToLower(name)]
	return ok
}

// RepoList is the repositories as "- name: what it is" lines, sorted.
func (c *Config) RepoList() string {
	var out []string
	for name, what := range c.GitHub.Repos {
		out = append(out, "- "+name+": "+what)
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// SystemPrompt renders the assistant's instructions.
func (c *Config) SystemPrompt() (string, error) {
	src := c.Assistant.Prompt
	if strings.TrimSpace(src) == "" {
		src = defaultPrompt
	}
	t, err := template.New("prompt").Option("missingkey=error").Parse(src)
	if err != nil {
		return "", fmt.Errorf("assistant prompt: %w", err)
	}
	var b strings.Builder
	if err := t.Execute(&b, c); err != nil {
		return "", fmt.Errorf("assistant prompt: %w", err)
	}
	return strings.TrimSpace(b.String()), nil
}

// FallbackText is the reply when the model gives none.
func (c *Config) FallbackText() string {
	if c.Assistant.Fallback != "" {
		return c.Assistant.Fallback
	}
	return "Sorry, I couldn't put an answer together. The [home page](/) is the best place to start looking."
}

// SearchDescription is the search tool's description for the model.
func (c *Config) SearchDescription() string {
	hint := c.Assistant.SearchHint
	if hint == "" {
		hint = "every page of " + c.Host()
	}
	return "Search " + hint + ". Returns sections with an id, url, page, heading and snippet."
}
