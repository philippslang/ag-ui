package aguiadk

import (
	"log/slog"
	"os"
	"strings"
)

// ConfigureLoggingFromEnv reads AGUIADK_LOG_LEVEL (or, for parity with
// the Python sibling, LOG_ROOT_LEVEL) and installs a slog text handler
// at that level as the default. Call once at process start before
// constructing the middleware. Unrecognized values are ignored — the
// existing default logger stays in place.
//
// Recognized values (case-insensitive): debug, info, warn, error.
//
// Go's slog uses one level per handler rather than Python's per-logger
// hierarchy, so the per-component env vars from the Python sibling
// (LOG_ADK_AGENT, LOG_EVENT_TRANSLATOR, …) don't have a direct mapping
// here. If you need component-level filtering, build your own
// slog.Handler that inspects the "component" attribute and pass the
// resulting *slog.Logger to HandlerWithOptions.
func ConfigureLoggingFromEnv() {
	raw := firstNonEmpty(
		os.Getenv("AGUIADK_LOG_LEVEL"),
		os.Getenv("LOG_ROOT_LEVEL"),
	)
	if raw == "" {
		return
	}
	level, ok := parseLogLevel(raw)
	if !ok {
		return
	}
	handler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	slog.SetDefault(slog.New(handler).With("module", "aguiadk"))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func parseLogLevel(s string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error", "err":
		return slog.LevelError, true
	}
	return 0, false
}
