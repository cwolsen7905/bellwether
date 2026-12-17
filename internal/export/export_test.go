package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ubixsys/ubixbellwether/internal/config"
	"github.com/ubixsys/ubixbellwether/internal/corpus"
)

var cfg = func() *config.Config {
	c, err := config.Load("../../examples/ubixsys.com/bellwether.yaml")
	if err != nil {
		panic(err)
	}
	return c
}()

func site(t *testing.T) *corpus.Corpus {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", `<html><head><title>uBixSys — home</title><meta name="description" content="Self-hosted tooling."></head><body><h1>uBixSys</h1><p>Self-hosted systems tooling for everyone.</p></body></html>`)
	write("ubixvault/index.html", `<html><head><title>uBixVault | uBixSys</title><meta name="description" content="A secrets manager."></head><body>
<section id="top"><h1>uBixVault</h1><p>A self-hosted secrets manager with Raft storage.</p></section>
<section id="install"><h2>Install it</h2><p>Run the Helm chart to install three replicas.</p><pre>helm install vault ./chart</pre></section></body></html>`)
	write("manual/guides/x/index.html", `<html><head><title>A guide</title><meta name="description" content="Do a thing."></head><body><h1>A guide</h1><p>Step one of the guide, explained at length here.</p></body></html>`)
	write("privacy/index.html", `<html><head><title>Privacy</title></head><body><h1>Privacy</h1><p>This site collects almost nothing at all, really.</p></body></html>`)
	c, err := corpus.Load(dir, " | uBixSys")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLLMsTxtGroupsAndLinksEveryPage(t *testing.T) {
	got := LLMsTxt(site(t), cfg)
	for _, want := range []string{
		"# uBixSys\n\n> ",
		"## Projects\n\n- [uBixVault](https://www.ubixsys.com/ubixvault/): A secrets manager.",
		"## Manual: guides\n\n- [A guide](https://www.ubixsys.com/manual/guides/x/): Do a thing.",
		"## About\n\n- [Privacy](https://www.ubixsys.com/privacy/)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "## Projects") > strings.Index(got, "## About") {
		t.Error("groups out of order")
	}
}

func TestLLMsFullKeepsSectionsLinksAndCode(t *testing.T) {
	got := LLMsFull(site(t), cfg)
	for _, want := range []string{
		"# uBixVault\n\nURL: https://www.ubixsys.com/ubixvault/\n\nA secrets manager.\n",
		"## Install it\n\nLink: https://www.ubixsys.com/ubixvault/#install\n\n",
		"```\nhelm install vault ./chart\n```",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "# uBixSys\n\nURL") > strings.Index(got, "# uBixVault\n\nURL") {
		t.Error("the home page should come first")
	}
}
