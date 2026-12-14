package audit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestLoggerStructuredJSONAndCorrelationFields(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(&buf)

	longCmd := strings.Repeat("a", maxAuditCommandLen+100)
	logger.Log(Event{
		Level:          "warn",
		Event:          EventExecOOM,
		UserID:         "user-42",
		ConversationID: "conv-99",
		RequestID:      "req-abc",
		SessionID:      "sess-1",
		SandboxID:      "sbx-1",
		Runtime:        "gvisor",
		Command:        longCmd,
		ExitCode:       IntPtr(137),
		DurationMS:     1234,
		OOMKilled:      true,
	})

	line := strings.TrimSpace(buf.String())
	var decoded map[string]any
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		t.Fatalf("unmarshal audit line: %v", err)
	}
	if decoded["user_id"] != "user-42" {
		t.Fatalf("expected user_id=user-42, got %v", decoded["user_id"])
	}
	if decoded["conversation_id"] != "conv-99" {
		t.Fatalf("expected conversation_id=conv-99, got %v", decoded["conversation_id"])
	}
	if decoded["request_id"] != "req-abc" {
		t.Fatalf("expected request_id=req-abc, got %v", decoded["request_id"])
	}
	if decoded["event"] != EventExecOOM {
		t.Fatalf("expected event=%s, got %v", EventExecOOM, decoded["event"])
	}
	if decoded["oom_killed"] != true {
		t.Fatalf("expected oom_killed=true, got %v", decoded["oom_killed"])
	}
	cmdStr, _ := decoded["command"].(string)
	if !strings.HasSuffix(cmdStr, "...[truncated]") {
		t.Fatalf("expected long command to be truncated, got len=%d", len(cmdStr))
	}
}

func TestLoggerConcurrentAndFile(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "audit.jsonl")
	logger, err := NewFileLogger(logPath)
	if err != nil {
		t.Fatalf("NewFileLogger: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			logger.Log(Event{
				Event:          EventLeaseClaim,
				UserID:         "u1",
				ConversationID: "c1",
				RequestID:      "r1",
			})
		}()
	}
	wg.Wait()
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read audit file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 20 {
		t.Fatalf("expected 20 audit lines, got %d", len(lines))
	}
	for i, l := range lines {
		var ev Event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("line %d invalid JSON: %v", i, err)
		}
	}
}
