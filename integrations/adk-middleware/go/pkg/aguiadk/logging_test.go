package aguiadk

import (
	"log/slog"
	"testing"
)

func TestParseLogLevel(t *testing.T) {
	cases := []struct {
		in   string
		want slog.Level
		ok   bool
	}{
		{"debug", slog.LevelDebug, true},
		{"DEBUG", slog.LevelDebug, true},
		{"  info  ", slog.LevelInfo, true},
		{"warn", slog.LevelWarn, true},
		{"warning", slog.LevelWarn, true},
		{"error", slog.LevelError, true},
		{"err", slog.LevelError, true},
		{"trace", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := parseLogLevel(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseLogLevel(%q) = %v, %v; want %v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if firstNonEmpty("", "x", "y") != "x" {
		t.Errorf("expected 'x'")
	}
	if firstNonEmpty("", "", "") != "" {
		t.Errorf("expected ''")
	}
}

func TestConfigureLoggingFromEnv_NoEnvIsNoOp(t *testing.T) {
	t.Setenv("AGUIADK_LOG_LEVEL", "")
	t.Setenv("LOG_ROOT_LEVEL", "")
	prior := slog.Default()
	ConfigureLoggingFromEnv()
	if slog.Default() != prior {
		t.Errorf("default logger should not change when no env is set")
	}
}

func TestConfigureLoggingFromEnv_InvalidValueIsNoOp(t *testing.T) {
	t.Setenv("AGUIADK_LOG_LEVEL", "verbose")
	prior := slog.Default()
	ConfigureLoggingFromEnv()
	if slog.Default() != prior {
		t.Errorf("invalid value should leave default logger untouched")
	}
}

func TestConfigureLoggingFromEnv_ValidValueReplacesDefault(t *testing.T) {
	prior := slog.Default()
	t.Setenv("AGUIADK_LOG_LEVEL", "debug")
	ConfigureLoggingFromEnv()
	if slog.Default() == prior {
		t.Errorf("default logger should have been replaced")
	}
	// Restore so other tests aren't affected.
	slog.SetDefault(prior)
}
