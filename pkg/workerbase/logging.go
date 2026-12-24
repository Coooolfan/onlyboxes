package workerbase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

var singleLineReplacer = strings.NewReplacer(
	"\r\n", "\\n",
	"\n", "\\n",
	"\r", "\\r",
)

func formatSingleLine(format string, args ...any) string {
	return singleLineReplacer.Replace(fmt.Sprintf(format, args...))
}

func init() {
	ConfigureLogging(DefaultLogLevel, DefaultLogFormat, false)
}

func ConfigureLogging(level, format string, addSource bool) {
	resolvedLevel := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		resolvedLevel = slog.LevelDebug
	case "warn":
		resolvedLevel = slog.LevelWarn
	case "error":
		resolvedLevel = slog.LevelError
	}
	options := &slog.HandlerOptions{
		Level:     resolvedLevel,
		AddSource: addSource,
	}
	var handler slog.Handler
	if strings.ToLower(strings.TrimSpace(format)) == "text" {
		handler = slog.NewTextHandler(os.Stdout, options)
	} else {
		handler = slog.NewJSONHandler(os.Stdout, options)
	}
	slog.SetDefault(slog.New(handler))
}

func Infof(format string, args ...any)  { slog.Info(formatSingleLine(format, args...)) }
func Warnf(format string, args ...any)  { slog.Warn(formatSingleLine(format, args...)) }
func Fatalf(format string, args ...any) { slog.Error(formatSingleLine(format, args...)); os.Exit(1) }

// RunMain configures logging, listens for SIGINT/SIGTERM, and executes run.
func RunMain(cfg BaseConfig, run func(context.Context) error) {
	ConfigureLogging(cfg.LogLevel, cfg.LogFormat, cfg.LogAddSource)
	if cfg.ConfigFile != "" {
		Infof("config file loaded: %s", cfg.ConfigFile)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			Infof("worker stopped: %v", err)
			return
		}
		Fatalf("worker stopped with error: %v", err)
	}
}
