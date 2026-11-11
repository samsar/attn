package daemon

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// NewLogger returns the daemon's logger: JSON lines on w at level (debug,
// info, warn or error; empty means info). The daemon logs agent ids, pids
// and kinds, never titles, names, cwds, prompts or transcript text.
func NewLogger(w io.Writer, level string) (*slog.Logger, error) {
	var l slog.Level
	switch strings.ToLower(level) {
	case "debug":
		l = slog.LevelDebug
	case "", "info":
		l = slog.LevelInfo
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		return nil, fmt.Errorf("ATTN_LOG_LEVEL must be debug, info, warn or error, not %q", level)
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l})), nil
}
