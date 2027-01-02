package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/cloud"
)

// A hosted query names the Reliant chat and thread it came from, on that rpc
// and no other, to Reliant's control plane only, and no other agent's session id
// on any. The local record of a query forge runs itself names the same.
func TestDBQueryNamesTheReliantChat(t *testing.T) {
	cases := []struct {
		name                string
		env                 map[string]string
		agent, chat, thread string
	}{
		{"reliant agent", map[string]string{"RELIANT_AGENT_SHELL": "1", "RELIANT_CHAT_ID": "chat-1", "RELIANT_THREAD_ID": "thread-1"}, "reliant", "chat-1", "thread-1"},
		{"codex", map[string]string{"CODEX_THREAD_ID": "codex-secret-thread"}, "codex", "", ""},
		{"both harnesses", map[string]string{"RELIANT_AGENT_SHELL": "1", "CODEX_THREAD_ID": "codex-secret-thread", "RELIANT_CHAT_ID": "chat-1"}, "reliant", "chat-1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"RELIANT_AGENT_SHELL", "CLAUDECODE", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "CURSOR_AGENT", "GEMINI_CLI", "RELIANT_CHAT_ID", "RELIANT_THREAD_ID"} {
				t.Setenv(name, tc.env[name])
			}
			var mu sync.Mutex
			seen := map[string]http.Header{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				seen[strings.TrimPrefix(r.URL.Path, "/")] = r.Header.Clone()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("{}"))
			}))
			t.Cleanup(srv.Close)

			// Every request lands on srv, whatever origin it was addressed to.
			clientFor := func(endpoint string) *cloud.Client {
				client := newDBQueryCloudClient(cloud.Endpoint{URL: endpoint}, cloud.Credential{Token: "t"}, time.Second)
				client.HTTP.Transport = roundTripTo(srv)
				return client
			}
			client := clientFor(cloud.DefaultEndpoint)
			const other = "controlplane.v1.DeployService/ResolveHostedProject"
			for _, procedure := range []string{procQueryDatabase, other} {
				if err := client.Call(context.Background(), procedure, map[string]any{}, &struct{}{}); err != nil {
					t.Fatalf("%s: %v", procedure, err)
				}
			}

			query := seen[procQueryDatabase]
			if chat, thread := query.Get(agentChatIDHeader), query.Get(agentThreadIDHeader); chat != tc.chat || thread != tc.thread {
				t.Errorf("query names chat %q thread %q, want %q %q", chat, thread, tc.chat, tc.thread)
			}
			if h := seen[other]; h.Get(agentChatIDHeader) != "" || h.Get(agentThreadIDHeader) != "" {
				t.Errorf("another rpc names the chat: %v", h)
			}
			for procedure, h := range seen {
				for name, values := range h {
					if strings.Contains(strings.Join(values, " "), "codex-secret-thread") {
						t.Errorf("%s sends another agent's id in %s", procedure, name)
					}
				}
			}

			if err := clientFor("https://cp.example.test").Call(context.Background(), procQueryDatabase, map[string]any{}, &struct{}{}); err != nil {
				t.Fatalf("another control plane: %v", err)
			}
			if h := seen[procQueryDatabase]; h.Get(agentChatIDHeader) != "" || h.Get(agentThreadIDHeader) != "" {
				t.Errorf("another control plane is told the chat: %v", h)
			}

			who := currentDBQueryActor("")
			if who.Agent != tc.agent || who.AgentChatID != tc.chat || who.AgentThreadID != tc.thread {
				t.Errorf("record names %q %q %q, want %q %q %q", who.Agent, who.AgentChatID, who.AgentThreadID, tc.agent, tc.chat, tc.thread)
			}
		})
	}
}

// A redirect from Reliant's control plane is not followed by a query that names
// a chat: net/http would carry the ids to wherever it points.
func TestDBQueryChatStaysOnReliantCloudAcrossARedirect(t *testing.T) {
	for name, value := range map[string]string{"RELIANT_AGENT_SHELL": "1", "RELIANT_CHAT_ID": "chat-1", "RELIANT_THREAD_ID": "thread-1"} {
		t.Setenv(name, value)
	}
	client := newDBQueryCloudClient(cloud.Endpoint{URL: cloud.DefaultEndpoint}, cloud.Credential{Token: "t"}, time.Second)
	var elsewhere []string
	client.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}
		if r.URL.Host != "admin.reliantapi.com" {
			elsewhere = append(elsewhere, r.URL.Host)
			return res, nil
		}
		res.StatusCode = http.StatusTemporaryRedirect
		res.Header.Set("Location", "https://elsewhere.example.test"+r.URL.Path)
		return res, nil
	})

	if err := client.Call(context.Background(), procQueryDatabase, map[string]any{}, &struct{}{}); err == nil {
		t.Error("a redirected query answered as if it had run")
	}
	if len(elsewhere) != 0 {
		t.Errorf("the redirect was followed to %v", elsewhere)
	}
}

// roundTripTo sends every request to srv.
func roundTripTo(srv *httptest.Server) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		to := r.Clone(r.Context())
		to.URL.Scheme, to.URL.Host, to.Host = "http", srv.Listener.Addr().String(), ""
		return srv.Client().Transport.RoundTrip(to)
	}
}
