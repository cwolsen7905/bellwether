package vault

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadKVLogsInWithTheServiceAccountThenReads(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/kubernetes/login":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["role"] != "bellwether-dev" || body["jwt"] != "sa-jwt" {
				http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
				return
			}
			w.Write([]byte(`{"auth":{"client_token":"t1"}}`))
		case "/v1/secret/data/bellwether/dev/db":
			if r.Header.Get("X-Vault-Token") != "t1" {
				http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
				return
			}
			w.Write([]byte(`{"data":{"data":{"host":"pg","port":5432,"dbname":"bellwether_dev","username":"bw","password":"p@ss/w:rd"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tok := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tok, []byte("sa-jwt\n"), 0o600)
	c := New(srv.URL, "bellwether-dev")
	c.TokenPath = tok
	s, err := c.ReadKV(context.Background(), "secret/data/bellwether/dev/db")
	if err != nil {
		t.Fatal(err)
	}
	u, err := PostgresURL(s)
	if err != nil {
		t.Fatal(err)
	}
	if u != "postgres://bw:p%40ss%2Fw%3Ard@pg:5432/bellwether_dev?sslmode=disable" {
		t.Errorf("url %s", u)
	}

	c.Role = "someone-else"
	if _, err := c.ReadKV(context.Background(), "secret/data/bellwether/dev/db"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("wrong role: %v", err)
	}
}

func TestPostgresURLNeedsTheEssentials(t *testing.T) {
	if _, err := PostgresURL(map[string]string{"host": "pg", "dbname": "d", "username": "u"}); err == nil {
		t.Error("missing password accepted")
	}
}
