package tools

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	waitUntilLogTailLines  = 10
	waitUntilReportTimeout = 5 * time.Second
	waitUntilReportMargin  = time.Second
)

type waitProgress struct {
	workDir       string
	logFile       string
	statusCommand string
	signature     string
	changedAt     time.Time
}

func (w *waitProgress) enabled() bool {
	return w.logFile != "" || w.statusCommand != ""
}

func (w *waitProgress) observe(ctx context.Context) (report string, unchanged time.Duration) {
	status := w.statusReport(ctx)
	info := w.logInfo()
	signature := status
	if info != nil {
		signature += fmt.Sprintf("\x00%d:%d", info.Size(), info.ModTime().UnixNano())
	}
	now := time.Now()
	if w.changedAt.IsZero() || signature != w.signature {
		firstLook := w.changedAt.IsZero()
		w.signature, w.changedAt = signature, now
		if firstLook && w.statusCommand == "" && info != nil && info.ModTime().Before(now) {
			w.changedAt = info.ModTime()
		}
	}
	return joinNonEmpty(status, w.logReport()), now.Sub(w.changedAt)
}

func (w *waitProgress) finalReport(ctx context.Context) string {
	limit := time.Now().Add(waitUntilReportTimeout)
	if deadline, ok := CallDeadline(ctx); ok && deadline.Add(-waitUntilReportMargin).Before(limit) {
		limit = deadline.Add(-waitUntilReportMargin)
	}
	reportCtx, cancel := context.WithDeadline(ctx, limit)
	defer cancel()
	return joinNonEmpty(w.statusReport(reportCtx), w.logReport())
}

func (w *waitProgress) statusReport(ctx context.Context) string {
	if w.statusCommand == "" {
		return ""
	}
	check := runWaitCheck(ctx, w.workDir, w.statusCommand)
	output := waitUntilTail(check.output)
	if output == "" {
		output = "(no output)"
	}
	return fmt.Sprintf("status_command (exit code %d):\n%s", check.exitCode, output)
}

func (w *waitProgress) logPath() string {
	if filepath.IsAbs(w.logFile) {
		return w.logFile
	}
	return filepath.Join(w.workDir, w.logFile)
}

func (w *waitProgress) logInfo() os.FileInfo {
	if w.logFile == "" {
		return nil
	}
	info, err := os.Stat(w.logPath())
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

func (w *waitProgress) logReport() string {
	if w.logFile == "" {
		return ""
	}
	info := w.logInfo()
	if info == nil {
		return fmt.Sprintf("log_file %s: missing or not a regular file", w.logFile)
	}
	header := fmt.Sprintf("log_file %s (%d bytes, modified %s, %s ago)", w.logFile, info.Size(), info.ModTime().Format(time.DateTime), max(time.Since(info.ModTime()), 0).Round(time.Second))
	tail, err := readLogTail(w.logPath(), info.Size())
	if err != nil {
		return header + ": " + err.Error()
	}
	if tail == "" {
		return header + ": no text yet"
	}
	return header + ":\n" + tail
}

func readLogTail(path string, size int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	offset := max(size-4*maxWaitUntilOutputTail, 0)
	data, err := io.ReadAll(io.NewSectionReader(file, offset, 4*maxWaitUntilOutputTail))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return waitUntilTail(strings.Join(lines[max(len(lines)-waitUntilLogTailLines, 0):], "\n")), nil
}

func waitUntilTail(output string) string {
	output = strings.TrimSpace(output)
	if len(output) > maxWaitUntilOutputTail {
		output = "..." + strings.ToValidUTF8(output[len(output)-maxWaitUntilOutputTail:], "")
	}
	return output
}

func joinNonEmpty(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "\n")
}
