package workerbase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
)

var singleLineReplacer = strings.NewReplacer(
	"\r\n", "\\n",
	"\n", "\\n",
	"\r", "\\r",
)

func formatSingleLine(format string, args ...any) string {
	return singleLineReplacer.Replace(fmt.Sprintf(format, args...))
}

func newLogHandler(w io.Writer, level, format string, addSource bool) slog.Handler {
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
	if strings.ToLower(strings.TrimSpace(format)) == "text" {
		return slog.NewTextHandler(w, options)
	}
	return slog.NewJSONHandler(w, options)
}

func ConfigureLogging(level, format string, addSource bool) {
	slog.SetDefault(slog.New(newLogHandler(os.Stdout, level, format, addSource)))
}

func logf(level slog.Level, format string, args ...any) {
	logger := slog.Default()
	if !logger.Enabled(context.Background(), level) {
		return
	}
	var pcs [1]uintptr
	runtime.Callers(3, pcs[:])
	r := slog.NewRecord(time.Now(), level, formatSingleLine(format, args...), pcs[0])
	_ = logger.Handler().Handle(context.Background(), r)
}

func Infof(format string, args ...any)  { logf(slog.LevelInfo, format, args...) }
func Warnf(format string, args ...any)  { logf(slog.LevelWarn, format, args...) }
func Fatalf(format string, args ...any) { logf(slog.LevelError, format, args...); os.Exit(1) }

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
