package claude

import (
	"bytes"
	"strings"
	"testing"
)

func BenchmarkReadHookPostToolUse2MiB(b *testing.B) {
	big := strings.Repeat("line of file contents with \\\"quotes\\\" and plain text\\n", 40000) // ~2.1 MiB
	small := strings.Repeat("arg line text ", 500)
	payload := []byte(`{"session_id":"0b1f6b8e-3c4d-4e5f-8a9b-0c1d2e3f4a5b","hook_event_name":"PostToolUse","tool_name":"Read","tool_input":{"file_path":"/tmp/big.txt","extra":"` + small + `"},"tool_response":{"content":"` + big + `"}}`)
	b.SetBytes(int64(len(payload)))
	b.Run("ReadHook", func(b *testing.B) {
		for b.Loop() {
			e := ReadHook(HookPostToolUse, payload)
			if e.SessionID == "" || e.Tool != "Read" {
				b.Fatalf("unexpected event: %+v", e)
			}
		}
	})
	b.Run("ReadHookReader", func(b *testing.B) {
		for b.Loop() {
			e := ReadHookReader(HookPostToolUse, bytes.NewReader(payload))
			if e.SessionID == "" || e.Tool != "Read" {
				b.Fatalf("unexpected event: %+v", e)
			}
		}
	})
}
