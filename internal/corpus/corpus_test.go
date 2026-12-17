package corpus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func site(t *testing.T) string {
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
	write("ubixvault/index.html", `<html><head><title>uBixVault — uBixSys</title></head><body>
<header class="site-header"><nav>Projects uBixGate</nav></header>
<section class="hero" id="top"><h1>uBixVault</h1><p>A self-hosted secrets manager with Raft storage.</p></section>
<section class="block" id="install"><h2>Install it</h2><p>Run the Helm chart to install three replicas.</p>
<pre>helm install vault ./chart</pre></section>
<footer>copyright footer text here</footer></body></html>`)
	write("manual/secrets/index.html", `<html><head><meta http-equiv="refresh" content="0;url=/x/"></head><body>moved moved moved moved</body></html>`)
	write("404.html", `<html><body><h1>Not found</h1><p>nothing here at all, sorry</p></body></html>`)
	return dir
}

func TestLoadSplitsAtHeadingsAndSkipsChrome(t *testing.T) {
	c, err := Load(site(t), " | uBixSys")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sections) != 2 {
		t.Fatalf("want 2 sections, got %d: %+v", len(c.Sections), c.Sections)
	}
	inst := c.Sections[1]
	if inst.Heading != "Install it" || inst.URL != "/ubixvault/#install" || inst.Page != "uBixVault" {
		t.Errorf("unexpected section %+v", inst)
	}
	if !strings.Contains(inst.Text, "helm install vault") {
		t.Errorf("code block lost: %q", inst.Text)
	}
	for _, s := range c.Sections {
		if strings.Contains(s.Text, "footer") || strings.Contains(s.Text, "Projects uBixGate") {
			t.Errorf("site chrome leaked into %q", s.Text)
		}
	}
	if c.Sections[0].URL != "/ubixvault/" {
		t.Errorf("hero should link to the page, got %s", c.Sections[0].URL)
	}
	if !c.HasPath("/ubixvault/") || !c.HasPath("/ubixvault") || c.HasPath("/manual/secrets/") {
		t.Error("HasPath wrong")
	}
	if !c.HasAnchor("/ubixvault/", "install") || !c.HasAnchor("/ubixvault", "top") || c.HasAnchor("/ubixvault/", "4") {
		t.Error("HasAnchor wrong")
	}
	// Ids must not look like links: the model copies URL-like ids into its answers.
	for _, s := range c.Sections {
		if strings.ContainsAny(s.ID, "/#") {
			t.Errorf("URL-like section id %q", s.ID)
		}
		if got, ok := c.Get(s.ID); !ok || got != s {
			t.Errorf("Get(%q) failed", s.ID)
		}
	}
}

func TestSearchRanksTheRightSection(t *testing.T) {
	c, err := Load(site(t), " | uBixSys")
	if err != nil {
		t.Fatal(err)
	}
	hits := c.Search("how do I install with helm", 5)
	if len(hits) == 0 || hits[0].Section.Heading != "Install it" {
		t.Fatalf("got %+v", hits)
	}
	if got := c.Search("kubernetes zebra", 5); len(got) != 0 {
		t.Errorf("unrelated query matched: %+v", got)
	}
}
