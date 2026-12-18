package bot

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/ubixsys/ubixbellwether/internal/config"
	"github.com/ubixsys/ubixbellwether/internal/corpus"
	"github.com/ubixsys/ubixbellwether/internal/llm"
)

type fakeCorpus struct{ secs map[string]*corpus.Section }

func (f fakeCorpus) Search(q string, k int) []corpus.Hit {
	var out []corpus.Hit
	for _, s := range f.secs {
		out = append(out, corpus.Hit{Section: s, Score: 1})
	}
	return out
}
func (f fakeCorpus) Get(id string) (*corpus.Section, bool) { s, ok := f.secs[id]; return s, ok }
func (f fakeCorpus) HasPath(p string) bool {
	return p == "/ubixvault/" || p == "/ubixvault" || p == "/manual/guides/"
}
func (f fakeCorpus) HasAnchor(p, id string) bool {
	return (p == "/ubixvault/" || p == "/ubixvault") && id == "install"
}

var vault = fakeCorpus{map[string]*corpus.Section{
	"s2": {ID: "s2", URL: "/ubixvault/#install", Page: "uBixVault", Heading: "Install", Text: "helm install"},
}}

// site is the ubixsys.com example config, so these tests also pin the behaviour Bellwether
// has in production.
var site = func() *config.Config {
	c, err := config.Load("../../examples/ubixsys.com/bellwether.yaml")
	if err != nil {
		panic(err)
	}
	return c
}()

func TestCheckLinks(t *testing.T) {
	cases := map[string]string{
		"See [install](/ubixvault/#install).":                      "See [install](/ubixvault/#install).",
		"See [made up](/ubixvault/nope/).":                         "See made up.",
		"See [part](/ubixvault/#4).":                               "See [part](/ubixvault/).",
		"See [part](/ubixvault#4) and [x](/nope/#install).":        "See [part](/ubixvault) and x.",
		"See [vault](https://www.ubixsys.com/ubixvault/#install).": "See [vault](/ubixvault/#install).",
		"See [vault](https://www.ubixsys.com/ubixvault/#4).":       "See [vault](/ubixvault/).",
		"See [home](https://www.ubixsys.com).":                     "See [home](/).",
		"See [gate](/ubixvault/#).":                                "See [gate](/ubixvault/).",
		"Go to https://www.ubixsys.com/ubixvault/#4.":              "Go to https://www.ubixsys.com/ubixvault/.",
		"See [repo](https://github.com/ubixsys/ubixgate/issues)":   "See [repo](https://github.com/ubixsys/ubixgate/issues)",
		"See [evil](https://github.com/someone/ubixgate)":          "See evil",
		"Go to https://evil.example/x, then":                       "Go to (link removed), then",
		"By [Christopher](https://www.brainchurts.com).":           "By [Christopher](https://www.brainchurts.com).",
		"By [x](https://www.brainchurts.com/admin).":               "By x.",
		"Go to https://www.ubixsys.com/ubixvault/.":                "Go to https://www.ubixsys.com/ubixvault/.",
		"[x](javascript:alert(1))":                                 "[x](javascript:alert(1))", // regex stops at ")": checked below
	}
	for in, want := range cases {
		got := CheckLinks(in, vault, site)
		if strings.Contains(in, "javascript") {
			if strings.Contains(got, "](javascript") {
				t.Errorf("javascript link survived: %q", got)
			}
			continue
		}
		if got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

// script plays back canned model rounds.
type script struct {
	rounds []*llm.Result
	seen   [][]llm.Message
	tools  []int
}

func (s *script) Chat(_ context.Context, msgs []llm.Message, tools []llm.Tool, onDelta func(string)) (*llm.Result, error) {
	s.seen = append(s.seen, msgs)
	s.tools = append(s.tools, len(tools))
	r := s.rounds[0]
	s.rounds = s.rounds[1:]
	if r.Content != "" {
		onDelta(r.Content)
	}
	return r, nil
}

type rec struct {
	status, deltas []string
	resets         int
}

func (r *rec) Status(t string) { r.status = append(r.status, t) }
func (r *rec) Delta(t string)  { r.deltas = append(r.deltas, t) }
func (r *rec) Reset()          { r.resets++ }

func call(name, args string) llm.ToolCall {
	c := llm.ToolCall{ID: name, Type: "function"}
	c.Function.Name, c.Function.Arguments = name, args
	return c
}

func TestAskRunsToolsThenAnswersWithCheckedLinks(t *testing.T) {
	m := &script{rounds: []*llm.Result{
		{Content: "Let me look.", ToolCalls: []llm.ToolCall{call("search_site", `{"query":"install"}`)}},
		{ToolCalls: []llm.ToolCall{call("read_section", `{"id":"s2"}`)}},
		{Content: "Use [Helm](/ubixvault/#install), not [this](https://evil.example).", Usage: llm.Usage{PromptTokens: 5, CompletionTokens: 3}},
	}}
	ev := &rec{}
	b := &Bot{Model: m, Corpus: vault, Config: site}
	a, err := b.Ask(context.Background(), nil, "how do I install vault?", "/ubixvault/", ev)
	if err != nil {
		t.Fatal(err)
	}
	if a.Text != "Use [Helm](/ubixvault/#install), not this." {
		t.Errorf("text %q", a.Text)
	}
	if len(a.Sources) != 1 || a.Sources[0].URL != "/ubixvault/#install" {
		t.Errorf("sources %+v", a.Sources)
	}
	if ev.resets != 1 || len(ev.status) != 2 {
		t.Errorf("events %+v", ev)
	}
	if strings.Join(a.Tools, ",") != "search_site,read_section" || a.Rounds != 3 || a.Fallback {
		t.Errorf("answer %+v", a)
	}
	last := m.seen[2]
	if last[len(last)-1].Role != "tool" || !strings.Contains(last[len(last)-1].Content, "helm install") {
		t.Errorf("tool result not passed back: %+v", last[len(last)-1])
	}
	if !strings.Contains(m.seen[0][0].Content, "/ubixvault/") {
		t.Error("system prompt lacks the page path")
	}
}

func TestLastRoundOffersNoToolsAndFallsBack(t *testing.T) {
	loop := &llm.Result{ToolCalls: []llm.ToolCall{call("search_site", `{"query":"x"}`)}}
	rounds := []*llm.Result{}
	for i := 1; i < MaxRounds; i++ {
		rounds = append(rounds, loop)
	}
	m := &script{rounds: append(rounds, &llm.Result{}, &llm.Result{})}
	a, err := (&Bot{Model: m, Corpus: vault, Config: site}).Ask(context.Background(), nil, "q", "", &rec{})
	if err != nil {
		t.Fatal(err)
	}
	if m.tools[MaxRounds-1] != 0 {
		t.Error("last round still offered tools")
	}
	if !a.Fallback || !strings.Contains(a.Text, "/manual/") {
		t.Errorf("want fallback, got %+v", a)
	}
}

func TestReportGapBuildsAnIssueOnlyForAListedRepo(t *testing.T) {
	m := &script{rounds: []*llm.Result{
		{ToolCalls: []llm.ToolCall{call("report_gap", `{"missing":"backups","project":"ubixvault","issue_title":"Document backups","issue_body":"How do I back up Raft?"}`)}},
		{Content: "The site doesn't cover backups yet."},
	}}
	a, _ := (&Bot{Model: m, Corpus: vault, Config: site}).Ask(context.Background(), nil, "how do I back up vault?", "", &rec{})
	if a.Gap == nil || !strings.HasPrefix(a.Gap.IssueURL, "https://github.com/ubixsys/ubixvault/issues/new?") {
		t.Fatalf("gap %+v", a.Gap)
	}
	u, _ := url.Parse(a.Gap.IssueURL)
	if body := u.Query().Get("body"); !strings.Contains(body, "> how do I back up vault?") {
		t.Errorf("issue body lacks the question: %q", body)
	}

	m = &script{rounds: []*llm.Result{
		{ToolCalls: []llm.ToolCall{call("report_gap", `{"missing":"x","project":"someone-else","issue_title":"t"}`)}},
		{Content: "ok"},
	}}
	a, _ = (&Bot{Model: m, Corpus: vault, Config: site}).Ask(context.Background(), nil, "q", "", &rec{})
	if a.Gap == nil || a.Gap.IssueURL != "" || a.Gap.Project != "" {
		t.Errorf("unlisted repo got an issue: %+v", a.Gap)
	}
}

func TestToolCallWrittenAsTextNeverReachesTheVisitor(t *testing.T) {
	loop := &llm.Result{ToolCalls: []llm.ToolCall{call("search_site", `{"query":"x"}`)}}
	raw := &llm.Result{Content: "<tool_call>\n<function=read_section>\n<parameter=id>\n/ubixvault/#6\n</parameter>\n</function>\n</tool_call>"}
	m := &script{rounds: []*llm.Result{loop, loop, loop, loop, raw, raw}}
	a, err := (&Bot{Model: m, Corpus: vault, Config: site}).Ask(context.Background(), nil, "cloudhsm?", "", &rec{})
	if err != nil {
		t.Fatal(err)
	}
	if !a.Fallback || strings.Contains(a.Text, "tool_call") {
		t.Errorf("raw tool call leaked: %+v", a)
	}
	if a.Gap == nil {
		t.Error("an unanswered question should be recorded as a gap")
	}
	last := m.seen[MaxRounds-1]
	if last[len(last)-1].Role != "system" {
		t.Error("the last round should be told to answer now")
	}
	if got := stripToolMarkup("Use Helm.\n<tool_call>\n<function=x>\n</function>\n</tool_call>"); got != "Use Helm." {
		t.Errorf("strip kept %q", got)
	}
}

func TestEmptyLastRoundIsAskedOnceMore(t *testing.T) {
	loop := &llm.Result{ToolCalls: []llm.ToolCall{call("search_site", `{"query":"x"}`)}}
	raw := &llm.Result{Content: "<tool_call>\n<function=search_site>\n</function>\n</tool_call>"}
	m := &script{rounds: []*llm.Result{loop, loop, loop, loop, raw, {Content: "See [install](/ubixvault/#install)."}}}
	a, err := (&Bot{Model: m, Corpus: vault, Config: site}).Ask(context.Background(), nil, "q", "", &rec{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Fallback || a.Text != "See [install](/ubixvault/#install)." {
		t.Errorf("want the second answer, got %+v", a)
	}
	if len(m.tools) != MaxRounds+1 || m.tools[MaxRounds] != 0 {
		t.Errorf("want one more call without tools, got %v", m.tools)
	}
}
