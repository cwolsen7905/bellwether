// Package bot is Bellwether's answer loop: a system prompt, three tools over the site, at most
// a few tool rounds, then a link check on the reply.
package bot

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ubixsys/ubixbellwether/internal/config"
	"github.com/ubixsys/ubixbellwether/internal/corpus"
	"github.com/ubixsys/ubixbellwether/internal/llm"
)

// MaxRounds bounds tool use per question; the last round is offered no tools, so it must answer.
// Five fits the longest useful path: search, read, search again, report_gap, answer.
const MaxRounds = 5

// lastRound is added before the last round. Without tools on offer, the model may otherwise
// write a tool call as plain text.
const lastRound = "You have used all your tool calls. Answer the visitor now from what you have read, in plain prose with links. If the site does not answer the question, say so and point to the closest page."

// retryLast follows a last round that produced no answer, usually because the model wrote a
// tool call as text although no tools were offered. Asked once more, it nearly always answers.
const retryLast = "Your reply was empty or a tool call, and no tools are left. Write your answer to the visitor now, as plain text with links to the pages you read."

// Chatter is the model; *llm.Client satisfies it.
type Chatter interface {
	Chat(ctx context.Context, msgs []llm.Message, tools []llm.Tool, onDelta func(string)) (*llm.Result, error)
}

// Events receives progress while an answer is built.
type Events interface {
	Status(text string) // "Searching the manual for …"
	Delta(text string)  // answer text as the model writes it
	Reset()             // drop streamed text: the model went on to call a tool
}

// Gap is recorded when the site does not answer a question.
type Gap struct {
	Question   string `json:"question"`
	Missing    string `json:"missing"`
	Project    string `json:"project,omitempty"`
	IssueTitle string `json:"issue_title,omitempty"`
	IssueBody  string `json:"issue_body,omitempty"`
	IssueURL   string `json:"issue_url,omitempty"`
}

type Source struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

// Answer is the finished reply and what went into it.
type Answer struct {
	Text         string
	Sources      []Source
	Gap          *Gap
	Tools        []string
	Rounds       int
	InputTokens  int
	OutputTokens int
	Fallback     bool // the model never produced an answer, so a fixed reply was used
	Duration     time.Duration
}

type Turn struct {
	Role    string // user | assistant
	Content string
}

type Bot struct {
	Model  Chatter
	Corpus corpus.Searcher
	Config *config.Config // the site: prompt, repositories, link rules
	Now    func() time.Time
}

func (b *Bot) Ask(ctx context.Context, history []Turn, question, pagePath string, ev Events) (*Answer, error) {
	start := time.Now()
	ans := &Answer{}
	msgs := []llm.Message{{Role: "system", Content: b.system(pagePath)}}
	for _, t := range history {
		msgs = append(msgs, llm.Message{Role: t.Role, Content: t.Content})
	}
	msgs = append(msgs, llm.Message{Role: "user", Content: question})

	read := map[string]*corpus.Section{} // sections whose text the model saw
	var final string
	for round := 1; round <= MaxRounds; round++ {
		ans.Rounds = round
		tools := b.tools()
		if round == MaxRounds {
			tools = nil
			msgs = append(msgs, llm.Message{Role: "system", Content: lastRound})
		}
		streamed := false
		res, err := b.Model.Chat(ctx, msgs, tools, func(d string) { streamed = true; ev.Delta(d) })
		if err != nil {
			return nil, err
		}
		ans.InputTokens += res.Usage.PromptTokens
		ans.OutputTokens += res.Usage.CompletionTokens
		if len(res.ToolCalls) == 0 {
			final = stripToolMarkup(res.Content)
			break
		}
		if streamed {
			ev.Reset()
		}
		msgs = append(msgs, llm.Message{Role: "assistant", Content: res.Content, ToolCalls: res.ToolCalls})
		for _, call := range res.ToolCalls {
			ans.Tools = append(ans.Tools, call.Function.Name)
			out := b.run(call, question, read, ans, ev)
			msgs = append(msgs, llm.Message{Role: "tool", ToolCallID: call.ID, Content: out})
		}
	}
	if final == "" && ans.Rounds == MaxRounds {
		ev.Reset()
		msgs = append(msgs, llm.Message{Role: "system", Content: retryLast})
		res, err := b.Model.Chat(ctx, msgs, nil, ev.Delta)
		if err != nil {
			return nil, err
		}
		ans.InputTokens += res.Usage.PromptTokens
		ans.OutputTokens += res.Usage.CompletionTokens
		if len(res.ToolCalls) == 0 {
			final = stripToolMarkup(res.Content)
		}
		if final == "" {
			ev.Reset()
		}
	}
	if final == "" {
		ans.Fallback = true
		ans.Text = b.Config.FallbackText()
		if ans.Gap == nil { // an unanswered question is a gap even when the model never said so
			ans.Gap = &Gap{Question: question, Missing: "Bellwether could not produce an answer"}
		}
	} else {
		ans.Text = CheckLinks(final, b.Corpus, b.Config)
		settleGap(ans, question)
	}
	ans.Sources = sources(ans.Text, read)
	ans.Duration = time.Since(start)
	return ans, nil
}

func (b *Bot) run(call llm.ToolCall, question string, read map[string]*corpus.Section, ans *Answer, ev Events) string {
	var args map[string]string
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return `{"error":"arguments were not valid JSON"}`
	}
	switch call.Function.Name {
	case "search_site":
		q := args["query"]
		ev.Status("Searching the site for “" + q + "”")
		hits := b.Corpus.Search(q, 6)
		if len(hits) == 0 {
			return `{"results":[],"note":"Nothing on the site matches. Try other words, or call report_gap."}`
		}
		type r struct{ ID, URL, Page, Heading, Snippet string }
		var out []r
		for _, h := range hits {
			s := h.Section
			out = append(out, r{s.ID, s.URL, s.Page, s.Heading, snippet(s.Text, 280)})
		}
		j, _ := json.Marshal(map[string]any{"results": out})
		return string(j)
	case "read_section":
		s, ok := b.Corpus.Get(args["id"])
		if !ok {
			return `{"error":"no section with that id; use an id from search_site"}`
		}
		ev.Status("Reading “" + s.Heading + "”")
		read[s.ID] = s
		j, _ := json.Marshal(map[string]string{"url": s.URL, "page": s.Page, "heading": s.Heading, "text": snippet(s.Text, 6000)})
		return string(j)
	case "report_gap":
		ev.Status("Noting what the site doesn't cover")
		q := strings.TrimSpace(args["question"])
		if q == "" || len(q) > 500 {
			q = question
		}
		g := &Gap{Question: q, Missing: args["missing"], Project: strings.ToLower(args["project"]),
			IssueTitle: args["issue_title"], IssueBody: args["issue_body"]}
		if b.Config.HasRepo(g.Project) && g.IssueTitle != "" {
			g.IssueURL = IssueURL(b.Config, g)
		} else {
			g.Project, g.IssueTitle, g.IssueBody = "", "", ""
		}
		ans.Gap = g
		if g.IssueURL != "" {
			return `{"recorded":true,"issue_draft":"shown to the visitor as an Open on GitHub button; do not paste a link to it"}`
		}
		return `{"recorded":true}`
	}
	return `{"error":"unknown tool"}`
}

var toolMarkup = regexp.MustCompile(`(?s)<tool_call>.*?(</tool_call>|$)|</?tool_call>|<function=[^>]*>.*?(</function>|$)`)

// stripToolMarkup removes tool calls the model wrote as text instead of making them.
func stripToolMarkup(s string) string {
	return strings.TrimSpace(toolMarkup.ReplaceAllString(s, ""))
}

// IssueURL prefills GitHub's new-issue form. The visitor files it from their own account:
// Bellwether holds no GitHub token and never files anything itself.
func IssueURL(cfg *config.Config, g *Gap) string {
	body := strings.TrimSpace(g.IssueBody)
	body += "\n\n---\nDrafted by Bellwether on " + cfg.Host() + " from this question:\n> " + strings.ReplaceAll(g.Question, "\n", "\n> ")
	v := url.Values{"title": {g.IssueTitle}, "body": {body}}
	return "https://github.com/" + cfg.GitHub.Owner + "/" + g.Project + "/issues/new?" + v.Encode()
}

// sources lists the sections the model read, in the order the reply links them first.
func sources(text string, read map[string]*corpus.Section) []Source {
	var out []Source
	seen := map[string]bool{}
	for _, s := range read {
		if seen[s.URL] {
			continue
		}
		seen[s.URL] = true
		out = append(out, Source{URL: s.URL, Title: s.Page + " — " + s.Heading})
	}
	pos := func(u string) int {
		if i := strings.Index(text, "]("+u); i >= 0 {
			return i
		}
		return len(text) + 1
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := pos(out[i].URL), pos(out[j].URL)
		if pi != pj {
			return pi < pj
		}
		return out[i].URL < out[j].URL
	})
	return out
}

func snippet(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (b *Bot) system(pagePath string) string {
	prompt, err := b.Config.SystemPrompt()
	if err != nil { // config.Load already rendered it once, so this is a programming error
		panic(err)
	}
	if b.Config.GitHub.Owner != "" && len(b.Config.GitHub.Repos) > 0 {
		prompt += "\n\nProjects and their GitHub repositories (github.com/" + b.Config.GitHub.Owner + "/<name>):\n" + b.Config.RepoList()
	}
	now := time.Now
	if b.Now != nil {
		now = b.Now
	}
	prompt += "\n\nToday is " + now().Format("2 January 2006") + "."
	if pagePath != "" {
		prompt += "\nThe visitor opened you from the page " + pagePath + "; questions like \"this\" probably mean that page.\n"
	}
	return prompt
}

// tools are the three the model may call. report_gap offers issue fields only when the site
// lists repositories.
func (b *Bot) tools() []llm.Tool {
	example := b.Config.Assistant.ExampleQuery
	if example == "" {
		example = "install configuration"
	}
	gap := map[string]any{
		"question": map[string]any{"type": "string", "description": "The visitor's question, rewritten to make sense without the rest of the chat"},
		"missing":  map[string]any{"type": "string", "description": "What the site should have said, in one sentence"},
	}
	gapDesc := "Record that the site does not answer the question."
	if len(b.Config.GitHub.Repos) > 0 {
		gapDesc = "Record that the site does not answer the question, or that the visitor reports a bug or wants a feature. With project, issue_title and issue_body, the visitor gets a prefilled GitHub issue to file."
		gap["project"] = map[string]any{"type": "string", "description": "Repository name from the list, when an issue fits"}
		gap["issue_title"] = map[string]any{"type": "string"}
		gap["issue_body"] = map[string]any{"type": "string", "description": "Markdown"}
	}
	return []llm.Tool{
		{Type: "function", Function: llm.ToolFunction{
			Name:        "search_site",
			Description: b.Config.SearchDescription(),
			Parameters: map[string]any{"type": "object", "required": []string{"query"}, "properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Keywords, e.g. \"" + example + "\""},
			}},
		}},
		{Type: "function", Function: llm.ToolFunction{
			Name:        "read_section",
			Description: "Read the full text of one section, by the id search_site returned.",
			Parameters: map[string]any{"type": "object", "required": []string{"id"}, "properties": map[string]any{
				"id": map[string]any{"type": "string"},
			}},
		}},
		{Type: "function", Function: llm.ToolFunction{
			Name:        "report_gap",
			Description: gapDesc,
			Parameters:  map[string]any{"type": "object", "required": []string{"missing"}, "properties": gap},
		}},
	}
}
