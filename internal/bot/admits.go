package bot

import (
	"regexp"
	"strings"
)

// The model is told to call report_gap whenever the site does not answer, but it sometimes
// writes "the site doesn't cover that" (or even "I've noted it") without calling it. These
// phrases, in the answer the visitor sees, are taken as the gap it did not record.
var admitsGap = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`\b(site|docs|documentation|manual|page)s? (doesn't|does not|don't|do not|didn't|did not) (document|cover|mention|list|say|show|describe|include)`,
	`\b(isn't|is not|aren't|are not|not) (documented|covered|mentioned|listed|described) (on|in|anywhere on) (the|this) (site|docs|documentation|manual)`,
	`\bno [^.\n]{0,80}\b(is|are) (documented|mentioned|listed|described) (on|in|anywhere on) (the|this) (site|docs|documentation|manual)`,
	`\b(isn't|is not|aren't|are not|nothing)( one| any| anything)? (on|in) (the|this) (site|docs|documentation|manual)\b`,
	`\bno mention of\b`,
	`\b(I've|I have) (noted|recorded|flagged|logged)\b`,
}, "|"))

// openOnGitHub finds a sentence that sends the visitor to the "Open on GitHub" button.
var openOnGitHub = regexp.MustCompile(`[^.!?\n]*Open on GitHub[^.!?\n]*[.!?]?[ \t]*`)

// AdmitsGap reports whether an answer says the site does not cover the question.
func AdmitsGap(text string) bool { return admitsGap.MatchString(text) }

// settleGap makes the answer and the gap record agree: an answer that admits a gap records
// one, and an answer never points at an "Open on GitHub" button the page will not show.
func settleGap(ans *Answer, question string) {
	if ans.Gap == nil && AdmitsGap(ans.Text) {
		ans.Gap = &Gap{Question: question, Missing: "the answer says the site does not cover it (report_gap was not called)"}
	}
	if ans.Gap == nil || ans.Gap.IssueURL == "" {
		ans.Text = strings.TrimSpace(openOnGitHub.ReplaceAllString(ans.Text, ""))
	}
}
