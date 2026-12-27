package manager

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// messages logs three lines through the manager's logger at level and
// returns the msg of every JSON line, and whether each line was JSON.
func messages(t *testing.T, level string) (map[string]string, bool) {
	t.Helper()
	var buf bytes.Buffer
	logger := useGlobalLogger(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: minLevel(level)}))
	logger.Info("a line")
	logger.V(1).Info("a verbose line")
	logger.V(4).Info("a very verbose line")
	logger.Error(nil, "an error")
	slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: minLevel(level)})).Warn("a warning")
	messages := map[string]string{}
	valid := true
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			valid = false
			t.Logf("%s: %q is not JSON", level, line)
			continue
		}
		msg, _ := entry["msg"].(string)
		level, _ := entry["level"].(string)
		messages[msg] = level
	}
	return messages, valid
}

// With logr, V(1) is slog level -1 and V(4) is slog.LevelDebug: the info
// handler prints V(0) only, the debug handler prints V(0) to V(4), and
// the error handler drops the Info lines. slog's Warn is level WARN.
func TestLoggerLevels(t *testing.T) {
	for _, tc := range []struct {
		level  string
		wanted map[string]bool
	}{
		{"debug", map[string]bool{"a line": true, "a verbose line": true, "a very verbose line": true, "an error": true, "a warning": true}},
		{"info", map[string]bool{"a line": true, "a verbose line": false, "a very verbose line": false, "an error": true, "a warning": true}},
		{"error", map[string]bool{"a line": false, "a verbose line": false, "a very verbose line": false, "an error": true, "a warning": false}},
	} {
		got, valid := messages(t, tc.level)
		if !valid {
			t.Errorf("%s: a line is not JSON", tc.level)
		}
		for msg, want := range tc.wanted {
			if _, present := got[msg]; present != want {
				t.Errorf("%s: %q logged = %v, want %v (%v)", tc.level, msg, present, want, got)
			}
		}
		if got["a warning"] != "" && got["a warning"] != "WARN" {
			t.Errorf("%s: the warning is at level %q, want WARN", tc.level, got["a warning"])
		}
	}
}
