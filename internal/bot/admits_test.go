package bot

import (
	"strings"
	"testing"
)

func TestAdmitsGap(t *testing.T) {
	yes := []string{
		"No — the uBixSys site doesn't document a Terraform provider for uBixVault.",
		"No Terraform provider for uBixVault is documented on the site.",
		"The site doesn't say.",
		"There isn't one on the site. I searched and found nothing.",
		"that's a gap — I've noted it so the docs can grow one.",
		"There is no mention of CloudHSM.",
	}
	no := []string{
		"Yes — uBixGate can do exactly that with forward_groups.",
		"The caller's own token is never sent upstream.",
		"It doesn't support stdio upstreams for forwarded groups.",
		"See the [limits](/ubixgate/#limits): rate limiting beyond the per-user limit is not included.",
	}
	for _, s := range yes {
		if !AdmitsGap(s) {
			t.Errorf("missed: %q", s)
		}
	}
	for _, s := range no {
		if AdmitsGap(s) {
			t.Errorf("false gap: %q", s)
		}
	}
}

func TestSettleGap(t *testing.T) {
	a := &Answer{Text: "The site doesn't cover that. I've recorded it — use the Open on GitHub button above to file it. Today the closest is [x](/x/)."}
	settleGap(a, "terraform?")
	if a.Gap == nil || a.Gap.Question != "terraform?" {
		t.Fatalf("gap not recorded: %+v", a.Gap)
	}
	if strings.Contains(a.Text, "Open on GitHub") || !strings.Contains(a.Text, "closest is [x](/x/)") {
		t.Errorf("text: %q", a.Text)
	}

	a = &Answer{Text: "Use the Open on GitHub button to file it.", Gap: &Gap{IssueURL: "https://github.com/o/r/issues/new"}}
	settleGap(a, "q")
	if !strings.Contains(a.Text, "Open on GitHub") {
		t.Error("removed a button the page does show")
	}

	a = &Answer{Text: "Yes: see [install](/ubixvault/#install)."}
	settleGap(a, "q")
	if a.Gap != nil {
		t.Error("recorded a gap for a plain answer")
	}
}
