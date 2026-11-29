package obs

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// NewLogger 创建 JSON 双输出日志（按天滚动 + stderr）。
func NewLogger(level, dir string) (*zap.Logger, func() error, error) {
	var threshold zapcore.Level
	if err := threshold.UnmarshalText([]byte(level)); err != nil {
		return nil, nil, errors.New("日志级别无效")
	}
	w := &dailyWriter{dir: dir, now: time.Now}
	if err := w.rotate(); err != nil {
		return nil, nil, err
	}
	encoder := zap.NewProductionEncoderConfig()
	encoder.EncodeTime = zapcore.ISO8601TimeEncoder
	logger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(encoder),
		zapcore.AddSync(io.MultiWriter(w, os.Stderr)),
		threshold,
	))
	return logger, w.Close, nil
}

type dailyWriter struct {
	mu   sync.Mutex
	dir  string
	day  string
	file *os.File
	now  func() time.Time
}

func (w *dailyWriter) rotate() error {
	day := w.now().Format("2006-01-02")
	if w.file != nil && w.day == day {
		return nil
	}
	if err := os.MkdirAll(w.dir, 0700); err != nil {
		return fmt.Errorf("创建日志目录：%w", err)
	}
	f, err := os.OpenFile(filepath.Join(w.dir, "fishd-"+day+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("打开日志文件：%w", err)
	}
	if w.file != nil {
		_ = w.file.Close()
	}
	w.file, w.day = f, day
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return err
	}
	cutoff := w.now().AddDate(0, 0, -6).Format("2006-01-02")
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "fishd-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		date := strings.TrimSuffix(strings.TrimPrefix(name, "fishd-"), ".log")
		if date < cutoff {
			_ = os.Remove(filepath.Join(w.dir, name))
		}
	}
	return nil
}

func (w *dailyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.rotate(); err != nil {
		return 0, err
	}
	return w.file.Write(p)
}

func (w *dailyWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := errors.Join(w.file.Sync(), w.file.Close())
	w.file = nil
	return err
}
