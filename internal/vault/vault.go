// Package vault reads Bellwether's database credentials from uBixVault at startup, the way
// Kelpie does: log in with the pod's ServiceAccount token (Kubernetes auth), read one KV v2
// secret, keep nothing on disk. uBixVault speaks HashiCorp Vault's HTTP API.
package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// DefaultTokenPath is where Kubernetes mounts the ServiceAccount token.
const DefaultTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"

type Client struct {
	Addr      string // https://vault.example.com
	Role      string // Kubernetes-auth role, e.g. bellwether-dev
	TokenPath string
	HTTP      *http.Client
}

func New(addr, role string) *Client {
	return &Client{Addr: strings.TrimRight(addr, "/"), Role: role, TokenPath: DefaultTokenPath,
		HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// ReadKV logs in and reads a KV v2 secret. path is the API path, e.g. secret/data/bellwether/dev/db.
func (c *Client) ReadKV(ctx context.Context, path string) (map[string]string, error) {
	jwt, err := os.ReadFile(c.TokenPath)
	if err != nil {
		return nil, fmt.Errorf("service account token: %w", err)
	}
	body, _ := json.Marshal(map[string]string{"role": c.Role, "jwt": strings.TrimSpace(string(jwt))})
	var login struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/auth/kubernetes/login", "", body, &login); err != nil {
		return nil, fmt.Errorf("vault login as %s: %w", c.Role, err)
	}
	if login.Auth.ClientToken == "" {
		return nil, fmt.Errorf("vault login as %s: no token returned", c.Role)
	}
	var kv struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/"+strings.TrimPrefix(path, "/"), login.Auth.ClientToken, nil, &kv); err != nil {
		return nil, fmt.Errorf("vault read %s: %w", path, err)
	}
	out := map[string]string{}
	for k, v := range kv.Data.Data {
		out[k] = fmt.Sprint(v)
	}
	return out, nil
}

func (c *Client) do(ctx context.Context, method, path, token string, body []byte, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.Addr+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Vault's error bodies name the problem ("permission denied") and never echo secrets.
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

// PostgresURL builds a connection URL from the secret's fields: host, port, dbname, username,
// password, and optional sslmode (default disable: the connection stays inside the cluster).
func PostgresURL(s map[string]string) (string, error) {
	for _, k := range []string{"host", "dbname", "username", "password"} {
		if s[k] == "" {
			return "", fmt.Errorf("vault secret is missing %q", k)
		}
	}
	port, ssl := s["port"], s["sslmode"]
	if port == "" {
		port = "5432"
	}
	if ssl == "" {
		ssl = "disable"
	}
	u := url.URL{Scheme: "postgres", User: url.UserPassword(s["username"], s["password"]),
		Host: s["host"] + ":" + port, Path: "/" + s["dbname"], RawQuery: "sslmode=" + url.QueryEscape(ssl)}
	return u.String(), nil
}
