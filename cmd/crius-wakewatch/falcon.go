package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// falconHub is the Falcon hub; falconToken is Crius's own hub token (the hub's "crius" scope, the token the falcon-crius
// MCP server reads through FALCON_CRIUS_TOKEN_FILE), never the daemon's full one.
const (
	falconHub   = "https://falcon.scifilab.space"
	falconToken = "~/.secrets/falcon_crius_token"
)

// falconSources reads the hub's GET /sources (wakewatch.FalconSource rows). A token file missing or empty, a hub not
// answering in signinWait, or an answer that is not 200 is an error: the watch says UNREAD, never OK.
func falconSources() ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	t, err := os.ReadFile(filepath.Join(home, strings.TrimPrefix(falconToken, "~/")))
	if err != nil {
		return nil, fmt.Errorf("Crius's Falcon hub token %s could not be read: %w", falconToken, err)
	}
	token := strings.TrimSpace(string(t))
	if token == "" {
		return nil, fmt.Errorf("Crius's Falcon hub token %s is empty", falconToken)
	}
	ctx, cancel := context.WithTimeout(context.Background(), signinWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, falconHub+"/sources", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the Falcon hub did not answer: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("the Falcon hub's answer could not be read: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the Falcon hub answered %s to GET /sources", res.Status)
	}
	return b, nil
}
