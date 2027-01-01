package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func validateHTTPURL(raw string) (string, error) {
	u, err := url.ParseRequestURI(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" {
		return "", errors.New("invalid probe URL")
	}
	return u.String(), nil
}

func resolveProbeURL(raw string) (string, error) {
	valid, err := validateHTTPURL(raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(valid)
	if err != nil {
		return "", err
	}
	// Default root URLs probe the auth-exempt /readyz endpoint so enabling
	// rpc.auth_token does not break container liveness/readiness probes.
	if u.Path == "" || u.Path == "/" {
		u.Path = "/readyz"
	} else {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return u.String(), nil
}

func runHealthcheck(rawURL string) error {
	targetURL, err := resolveProbeURL(rawURL)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// #nosec G107,G704 -- targetURL validated for http/https scheme via resolveProbeURL
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return fmt.Errorf("request creation failed: %w", err)
	}

	client := http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// #nosec G704 -- operator-configured RPC healthcheck URL validated above
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("node unreachable")
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status: %d", resp.StatusCode)
	}
	const maxProbeBytes = 32
	expected := map[string]string{"/healthz": "ok", "/livez": "alive", "/readyz": "ready"}[req.URL.Path]
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeBytes+1))
	if err != nil || len(body) > maxProbeBytes || expected == "" || strings.TrimSpace(string(body)) != expected {
		return errors.New("invalid probe response")
	}
	return nil
}

func main() {
	// A tiny healthcheck client to run inside scratch docker containers.
	// Probes the auth-exempt /readyz endpoint by default.
	rawURL := "http://127.0.0.1:8545/readyz"
	if env := os.Getenv("OENEXA_RPC_URL"); env != "" {
		rawURL = env
	} else if env := os.Getenv("RPC_URL"); env != "" {
		rawURL = env
	}
	if len(os.Args) > 1 && os.Args[1] != "" {
		rawURL = os.Args[1]
	}

	if err := runHealthcheck(rawURL); err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}
