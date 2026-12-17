// Package eval runs Bellwether's answer set against the real model and the real site, in the
// format Vee uses in project-neptune: each case is asked several times and passes when most
// runs meet every expectation. Use it before changing the prompt, the tools or the model.
package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ubixsys/ubixbellwether/internal/bot"
)

type Case struct {
	Name    string     `json:"name"`
	Why     string     `json:"why"`
	Ask     string     `json:"ask"`
	Page    string     `json:"page,omitempty"`
	History []bot.Turn `json:"history,omitempty"`
	Expect  Expect     `json:"expect"`
}

type Expect struct {
	Calls       []string `json:"calls,omitempty"`       // tools that must be called
	Contains    []string `json:"contains,omitempty"`    // each must appear (case-insensitive); "a|b" means either
	NotContains []string `json:"notContains,omitempty"` // none may appear (case-insensitive)
	MinLinks    int      `json:"minLinks,omitempty"`
	Links       []string `json:"links,omitempty"` // a link whose target starts with each must appear; "a|b" means either
	Gap         *bool    `json:"gap,omitempty"`   // report_gap called, or not
	Issue       *bool    `json:"issue,omitempty"` // an issue draft offered, or not
}

type Result struct {
	Case    string   `json:"case"`
	Passed  bool     `json:"passed"`
	Runs    int      `json:"runs"`
	Passes  int      `json:"passes"`
	Reasons []string `json:"reasons,omitempty"`
}

func Load(path string) ([]Case, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cs []Case
	return cs, json.Unmarshal(b, &cs)
}

// Show prints every answer, not only failures.
var Show bool

type quiet struct{}

func (quiet) Status(string) {}
func (quiet) Delta(string)  {}
func (quiet) Reset()        {}

// Run asks every case runs times; a case passes on a majority. only, when set, filters by name.
func Run(ctx context.Context, b *bot.Bot, cases []Case, runs int, only string, out io.Writer) ([]Result, error) {
	var results []Result
	for _, c := range cases {
		if only != "" && !strings.Contains(c.Name, only) {
			continue
		}
		r := Result{Case: c.Name, Runs: runs}
		for i := 0; i < runs; i++ {
			start := time.Now()
			a, err := b.Ask(ctx, c.History, c.Ask, c.Page, quiet{})
			if err != nil {
				return results, fmt.Errorf("%s: %w", c.Name, err)
			}
			fails := Check(c.Expect, a)
			if len(fails) == 0 {
				r.Passes++
			} else {
				r.Reasons = append(r.Reasons, fmt.Sprintf("run %d: %s\n       answer: %q", i+1, strings.Join(fails, "; "), truncate(a.Text, 400)))
			}
			fmt.Fprintf(out, "  %-40s run %d %s (%s, tools %v)\n", c.Name, i+1, mark(len(fails) == 0), time.Since(start).Round(100*time.Millisecond), a.Tools)
			if Show {
				fmt.Fprintf(out, "      %s\n", strings.ReplaceAll(a.Text, "\n", "\n      "))
			}
		}
		r.Passed = r.Passes*2 > runs
		results = append(results, r)
	}
	return results, nil
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func mark(ok bool) string {
	if ok {
		return "pass"
	}
	return "FAIL"
}

var link = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// Check returns what the answer got wrong.
func Check(e Expect, a *bot.Answer) []string {
	var fails []string
	low := strings.ToLower(a.Text)
	for _, call := range e.Calls {
		if !slices.Contains(a.Tools, call) {
			fails = append(fails, "did not call "+call)
		}
	}
	for _, want := range e.Contains {
		found := false
		for _, alt := range strings.Split(want, "|") {
			if strings.Contains(low, strings.ToLower(alt)) {
				found = true
			}
		}
		if !found {
			fails = append(fails, fmt.Sprintf("missing %q", want))
		}
	}
	for _, bad := range e.NotContains {
		if strings.Contains(low, strings.ToLower(bad)) {
			fails = append(fails, fmt.Sprintf("contains %q", bad))
		}
	}
	links := link.FindAllStringSubmatch(a.Text, -1)
	if len(links) < e.MinLinks {
		fails = append(fails, fmt.Sprintf("%d links, want %d", len(links), e.MinLinks))
	}
	for _, prefix := range e.Links {
		ok := false
		for _, l := range links {
			for _, alt := range strings.Split(prefix, "|") {
				if strings.HasPrefix(l[1], alt) {
					ok = true
				}
			}
		}
		if !ok {
			fails = append(fails, "no link to "+prefix)
		}
	}
	if e.Gap != nil && *e.Gap != (a.Gap != nil) {
		fails = append(fails, fmt.Sprintf("gap recorded=%v, want %v", a.Gap != nil, *e.Gap))
	}
	issue := a.Gap != nil && a.Gap.IssueURL != ""
	if e.Issue != nil && *e.Issue != issue {
		fails = append(fails, fmt.Sprintf("issue drafted=%v, want %v", issue, *e.Issue))
	}
	if a.Fallback {
		fails = append(fails, "fell back")
	}
	return fails
}
