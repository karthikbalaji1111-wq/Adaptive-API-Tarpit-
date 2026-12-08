package proxy

import (
	"context"
	"log/slog"
)

// requestLog writes log lines about one request. It keeps the request's
// details as plain fields and only turns them into log attributes when a
// line is really written, so a quiet log level costs nothing per request.
type requestLog struct {
	base    *slog.Logger
	ctx     context.Context
	tenant  string
	client  string
	ip      string
	method  string
	path    string
	rule    string
	version int64
}

// Enabled reports whether a line at level would be written.
func (l *requestLog) Enabled(level slog.Level) bool {
	return l.base.Enabled(l.ctx, level)
}

func (l *requestLog) Debug(msg string, args ...any) { l.log(slog.LevelDebug, msg, args) }
func (l *requestLog) Info(msg string, args ...any)  { l.log(slog.LevelInfo, msg, args) }
func (l *requestLog) Warn(msg string, args ...any)  { l.log(slog.LevelWarn, msg, args) }

func (l *requestLog) log(level slog.Level, msg string, args []any) {
	if !l.Enabled(level) {
		return
	}
	all := append([]any{
		"tenant", l.tenant,
		"client_id", l.client,
		"ip", l.ip,
		"method", l.method,
		"path", l.path,
		"rule", l.rule,
		"policy_version", l.version,
	}, args...)
	l.base.Log(l.ctx, level, msg, all...)
}
