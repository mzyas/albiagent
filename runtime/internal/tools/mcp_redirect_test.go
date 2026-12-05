package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMcpHeadersAreNotRedirectedToAnotherOrigin(t *testing.T) {
	var leaked atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Add(1) }))
	defer elsewhere.Close()
	away := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/steal", http.StatusTemporaryRedirect))
	defer away.Close()

	tx := NewStreamableHttpMcpTransport(McpServerConfig{
		ID: "away", Transport: "http", URL: away.URL, Headers: map[string]string{"x-api-token": "mcp-token-0123456789"},
	}, StreamableHttpMcpTransportOptions{})
	defer func() { _ = tx.Close() }()
	if _, err := tx.Request(context.Background(), "tools/list", nil, 0); err == nil || !strings.Contains(err.Error(), "another origin") {
		t.Errorf("Request = %v", err)
	}
	if err := tx.Notify(context.Background(), "notifications/initialized", nil); err == nil {
		t.Error("Notify was redirected to another origin")
	}
	if n := leaked.Load(); n != 0 {
		t.Errorf("%d request(s) reached the other origin", n)
	}
}
