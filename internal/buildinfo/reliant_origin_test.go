package buildinfo

import "testing"

// Only a Reliant agent's own chat and thread are ever returned: another agent's
// session id is not read, whether it runs alone or beside Reliant's markers.
func TestReliantOrigin(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		env          map[string]string
		chat, thread string
	}{
		{"reliant agent", map[string]string{"RELIANT_AGENT_SHELL": "1", "RELIANT_CHAT_ID": "chat-1", "RELIANT_THREAD_ID": "thread-1"}, "chat-1", "thread-1"},
		{"a run step has no thread", map[string]string{"RELIANT_AGENT_SHELL": "1", "RELIANT_CHAT_ID": "chat-1"}, "chat-1", ""},
		{"codex", map[string]string{"CODEX_THREAD_ID": "codex-thread", "CODEX_SESSION_ID": "codex-session"}, "", ""},
		{"ids without an agent's shell", map[string]string{"RELIANT_CHAT_ID": "chat-1", "CODEX_THREAD_ID": "codex-thread"}, "", ""},
		{"both harnesses", map[string]string{"RELIANT_AGENT_SHELL": "1", "CODEX_THREAD_ID": "codex-thread", "RELIANT_CHAT_ID": "chat-1"}, "chat-1", ""},
		{"values that do not fit", map[string]string{"RELIANT_AGENT_SHELL": "1", "RELIANT_CHAT_ID": "a\nheader", "RELIANT_THREAD_ID": "two words"}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chat, thread := ReliantOrigin(func(name string) string { return tc.env[name] })
			if chat != tc.chat || thread != tc.thread {
				t.Fatalf("ReliantOrigin = %q, %q, want %q, %q", chat, thread, tc.chat, tc.thread)
			}
		})
	}
}
