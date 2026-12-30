package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMCPHTTPIdentity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.UserAgent(); got != "Polo-Agent" {
			t.Errorf("User-Agent %q", got)
		}
		var call struct {
			Params struct {
				ClientInfo struct {
					Name string `json:"name"`
				} `json:"clientInfo"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil || call.Params.ClientInfo.Name != "Polo-Agent" {
			t.Errorf("MCP initialization identity %q, error %v", call.Params.ClientInfo.Name, err)
		}
		fmt.Fprintln(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer srv.Close()
	h := newHTTPConn(Config{URL: srv.URL})
	if err := h.initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
}
