// Command bellwether answers visitors' questions about a documentation site from its pages,
// runs its eval, or writes the site as text for other programs.
//
//	bellwether              serve (configured by the config file and environment, below)
//	bellwether eval [-runs 3] [-only name] [-cases evals.json]
//	bellwether export       write llms.txt and llms-full.txt into SITE_DIR (run at site build time)
//
// The config file describes the site (name, address, prompt, repositories, link rules); see
// examples/. Environment:
//
//	BELLWETHER_CONFIG  the config file (default /etc/bellwether/bellwether.yaml)
//	LISTEN             address to listen on (default :8080)
//	SITE_DIR           the built site's HTML (default /site)
//	LLM_URL            llama-swap in front of an OpenAI-compatible server (default http://localhost:8080)
//	LLM_MODEL          model id; must be the one already loaded (required to serve or eval)
//	LLM_REASONING      reasoning_effort for the chat template (default low; "" = server default)
//	MAX_CONCURRENT     questions answered at once (default 2)
//	DATABASE_URL       PostgreSQL, for local use; in Kubernetes the VAULT_* variables can supply it
//	VAULT_ADDR         uBixVault (or HashiCorp Vault), e.g. https://vault.example.com
//	VAULT_K8S_ROLE     Kubernetes-auth role, e.g. bellwether
//	VAULT_DB_PATH      KV v2 path of the credentials, e.g. secret/data/bellwether/db
//	                   With none of DATABASE_URL or VAULT_*, everything is kept in memory.
//	RETENTION_DAYS     purge conversations idle longer than this (default 90)
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ubixsys/ubixbellwether/internal/bot"
	"github.com/ubixsys/ubixbellwether/internal/config"
	"github.com/ubixsys/ubixbellwether/internal/corpus"
	"github.com/ubixsys/ubixbellwether/internal/eval"
	"github.com/ubixsys/ubixbellwether/internal/export"
	"github.com/ubixsys/ubixbellwether/internal/llm"
	"github.com/ubixsys/ubixbellwether/internal/server"
	"github.com/ubixsys/ubixbellwether/internal/store"
	"github.com/ubixsys/ubixbellwether/internal/vault"
)

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfgPath := env("BELLWETHER_CONFIG", "/etc/bellwether/bellwether.yaml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bellwether: config:", err)
		os.Exit(1)
	}
	site := env("SITE_DIR", "/site")
	c, err := corpus.Load(site, cfg.Site.TitleSuffix)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bellwether: loading the site:", err)
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "export" {
		os.Exit(runExport(c, cfg, site))
	}
	model := llm.New(env("LLM_URL", "http://localhost:8080"), os.Getenv("LLM_MODEL"))
	if model.Model == "" {
		fmt.Fprintln(os.Stderr, "bellwether: set LLM_MODEL to the model id llama-swap serves")
		os.Exit(1)
	}
	model.Reasoning = env("LLM_REASONING", "low")
	b := &bot.Bot{Model: model, Corpus: c, Config: cfg}

	if len(os.Args) > 1 && os.Args[1] == "eval" {
		os.Exit(runEval(b, model, filepath.Join(filepath.Dir(cfgPath), "evals.json"), os.Args[2:]))
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dsn, err := databaseURL(ctx, log)
	if err != nil {
		// Exit, so the pod restarts and the failure shows, rather than quietly losing conversations.
		fmt.Fprintln(os.Stderr, "bellwether: database credentials:", err)
		os.Exit(1)
	}
	var st store.Store = store.NewMemory()
	if dsn != "" {
		pg, err := store.OpenPostgres(ctx, dsn)
		if err != nil {
			fmt.Fprintln(os.Stderr, "bellwether: database:", err)
			os.Exit(1)
		}
		defer pg.Close()
		st = pg
	} else {
		log.Warn("bellwether.no_database", "note", "no DATABASE_URL or VAULT_*: conversations are kept in memory and lost on restart")
	}
	go purge(ctx, st, envInt("RETENTION_DAYS", 90), log)

	srv := server.New(b, st, model, model.Model, envInt("MAX_CONCURRENT", 2), log)
	hs := &http.Server{Addr: env("LISTEN", ":8080"), Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	log.Info("bellwether.start", "site", cfg.URL(), "listen", hs.Addr, "sections", len(c.Sections), "model", model.Model, "llm", model.BaseURL)
	if err := hs.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, "bellwether:", err)
		os.Exit(1)
	}
}

// databaseURL comes from DATABASE_URL, else from uBixVault, else "" (in memory).
func databaseURL(ctx context.Context, log *slog.Logger) (string, error) {
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		return dsn, nil
	}
	addr, role, path := os.Getenv("VAULT_ADDR"), os.Getenv("VAULT_K8S_ROLE"), os.Getenv("VAULT_DB_PATH")
	if addr == "" && role == "" && path == "" {
		return "", nil
	}
	if addr == "" || role == "" || path == "" {
		return "", fmt.Errorf("set all of VAULT_ADDR, VAULT_K8S_ROLE and VAULT_DB_PATH")
	}
	c := vault.New(addr, role)
	var err error
	for attempt := 1; attempt <= 5; attempt++ { // ride out a vault restart
		var secret map[string]string
		if secret, err = c.ReadKV(ctx, path); err == nil {
			log.Info("bellwether.vault", "role", role, "path", path, "note", "database credentials read")
			return vault.PostgresURL(secret)
		}
		log.Warn("bellwether.vault_retry", "attempt", attempt, "err", err.Error())
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(attempt) * 3 * time.Second):
		}
	}
	return "", err
}

func purge(ctx context.Context, st store.Store, days int, log *slog.Logger) {
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		n, err := st.Purge(ctx, time.Now().AddDate(0, 0, -days))
		if err != nil {
			log.Error("bellwether.purge_failed", "err", err.Error())
		} else if n > 0 {
			log.Info("bellwether.purge", "conversations", n, "older_than_days", days)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// runExport writes the site as text beside its HTML, for other programs (assistants, agents).
func runExport(c *corpus.Corpus, cfg *config.Config, site string) int {
	for name, text := range map[string]string{"llms.txt": export.LLMsTxt(c, cfg), "llms-full.txt": export.LLMsFull(c, cfg)} {
		if err := os.WriteFile(filepath.Join(site, name), []byte(text), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "bellwether export:", err)
			return 1
		}
		fmt.Printf("wrote %s (%d bytes)\n", filepath.Join(site, name), len(text))
	}
	return 0
}

func runEval(b *bot.Bot, model *llm.Client, defaultCases string, args []string) int {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	runs := fs.Int("runs", 3, "times to ask each case; a case passes on a majority")
	only := fs.String("only", "", "run only cases whose name contains this")
	path := fs.String("cases", defaultCases, "the answer set (default: evals.json beside the config)")
	jsonOut := fs.String("json", "", "also write results here")
	fs.BoolVar(&eval.Show, "show", false, "print every answer")
	fs.Parse(args)

	if s := model.Check(context.Background()); s != llm.StatusReady {
		fmt.Fprintf(os.Stderr, "bellwether eval: %s is not the loaded model (%s); not forcing a swap on the shared GPU\n", model.Model, s)
		return 2
	}
	cases, err := eval.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bellwether eval:", err)
		return 2
	}
	results, err := eval.Run(context.Background(), b, cases, *runs, *only, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bellwether eval:", err)
		return 2
	}
	failed := 0
	fmt.Println()
	for _, r := range results {
		if !r.Passed {
			failed++
			fmt.Printf("FAIL %s (%d/%d)\n", r.Case, r.Passes, r.Runs)
			for _, why := range r.Reasons {
				fmt.Println("     " + why)
			}
		}
	}
	fmt.Printf("%d/%d cases passed (model %s, reasoning %q)\n", len(results)-failed, len(results), model.Model, model.Reasoning)
	if *jsonOut != "" {
		b, _ := json.MarshalIndent(map[string]any{"model": model.Model, "reasoning": model.Reasoning, "at": time.Now().UTC(), "results": results}, "", "  ")
		os.WriteFile(*jsonOut, b, 0o644)
	}
	if failed > 0 {
		return 1
	}
	return 0
}
