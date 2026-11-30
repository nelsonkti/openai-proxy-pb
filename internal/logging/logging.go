package logging

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"

	"openai-proxy/internal/config"
)

const defaultMaxSizeMB = 100

func New(cfg config.LoggingConfig) (*slog.Logger, io.Closer, error) {
	if err := os.MkdirAll(cfg.Path, 0o755); err != nil {
		return nil, nil, err
	}

	file := &lumberjack.Logger{
		Filename:   filepath.Join(cfg.Path, "openai-proxy.log"),
		MaxSize:    defaultMaxSizeMB,
		MaxBackups: cfg.MaxFiles - 1,
		Compress:   true,
	}
	writer := io.MultiWriter(os.Stderr, file)
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		location = time.FixedZone("Asia/Shanghai", 8*60*60)
	}
	logger := slog.New(slog.NewTextHandler(writer, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey {
				attr.Value = slog.TimeValue(attr.Value.Time().In(location))
			}
			return attr
		},
	}))
	return logger, file, nil
}
