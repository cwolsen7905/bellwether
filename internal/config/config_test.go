package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bellwether.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExamplesLoad(t *testing.T) {
	for _, p := range []string{"../../examples/ubixsys.com/bellwether.yaml", "../../examples/minimal/bellwether.yaml"} {
		if _, err := Load(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestMinimalUsesTheBuiltInPrompt(t *testing.T) {
	c, err := Load(write(t, "site: {name: Acme Docs, url: https://docs.acme.test}\n"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := c.SystemPrompt()
	if !strings.Contains(p, "the guide on docs.acme.test, the site of Acme Docs.") || !strings.Contains(p, "only cover Acme Docs") {
		t.Errorf("prompt not rendered for the site:\n%s", p)
	}
	if strings.Contains(p, "Open on GitHub") || strings.Contains(p, "{{") {
		t.Errorf("prompt offers issues with no repositories, or kept template text:\n%s", p)
	}
	if !strings.Contains(c.FallbackText(), "[home page](/)") {
		t.Error(c.FallbackText())
	}
}

func TestPromptFileIsRelativeToTheConfig(t *testing.T) {
	p := write(t, "site: {name: Acme, url: https://acme.test}\nassistant: {prompt_file: p.md}\n")
	os.WriteFile(filepath.Join(filepath.Dir(p), "p.md"), []byte("You help with {{.Site.Name}}."), 0o644)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.SystemPrompt(); got != "You help with Acme." {
		t.Errorf("got %q", got)
	}
}

func TestRejects(t *testing.T) {
	for name, body := range map[string]string{
		"unknown key":         "site: {name: A, url: https://a.test}\nsite_url: x\n",
		"no name":             "site: {url: https://a.test}\n",
		"url with a path":     "site: {name: A, url: https://a.test/docs/}\n",
		"no scheme":           "site: {name: A, url: a.test}\n",
		"repos without owner": "site: {name: A, url: https://a.test}\ngithub: {repos: {x: y}}\n",
		"bad template":        "site: {name: A, url: https://a.test}\nassistant: {prompt: \"{{.Nope}}\"}\n",
	} {
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHostsAndRepos(t *testing.T) {
	c, _ := Load(write(t, "site: {name: A, url: https://www.a.test/, aliases: [a.test]}\ngithub: {owner: acme, repos: {Widget: w}}\n"))
	if c.URL() != "https://www.a.test" || !c.SiteHost("A.test") || c.SiteHost("b.test") {
		t.Error("hosts")
	}
	if !c.HasRepo("widget") || !c.HasRepo("WIDGET") || c.HasRepo("other") {
		t.Error("repository names should match in any case")
	}
}
