// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package logger

import (
	"context"
	"fmt"
	"log/slog"
)

// WithMasking returns ctx with a logger that passes each message and each
// attribute value through mask before it is written. A logger derived from
// it, with With or WithValues, masks too. A fixed logger stays fixed.
func WithMasking(ctx context.Context, mask func(string) string) context.Context {
	if fixed, ok := ctx.Value(fixedKey{}).(Logger); ok {
		return WithFixedLogger(ctx, masked(fixed, mask))
	}
	return WithLogger(ctx, masked(FromContext(ctx), mask))
}

// masked returns l masking with mask. A logger built by NewLogger masks in
// its handler, so debug records keep the caller's source location.
func masked(l Logger, mask func(string) string) Logger {
	app, ok := l.(*appLogger)
	if !ok {
		return &maskingLogger{logger: l, mask: mask}
	}
	// Records pass through the handlers of every layer. Write bypasses
	// them, so it applies the mask of every layer itself.
	writeMask := mask
	if inner := app.mask; inner != nil {
		writeMask = func(text string) string { return inner(mask(text)) }
	}
	return &appLogger{
		logger:         slog.New(&maskingHandler{handler: app.logger.Handler(), mask: mask}),
		guardedHandler: app.guardedHandler,
		quiet:          app.quiet,
		debug:          app.debug,
		mask:           writeMask,
	}
}

// maskingHandler masks the message and attributes of each record before
// the handler it wraps formats them.
type maskingHandler struct {
	handler slog.Handler
	mask    func(string) string
}

var _ slog.Handler = (*maskingHandler)(nil)

// Enabled implements slog.Handler.
func (h *maskingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.handler.Enabled(ctx, level)
}

// Handle implements slog.Handler.
func (h *maskingHandler) Handle(ctx context.Context, record slog.Record) error {
	out := slog.NewRecord(record.Time, record.Level, h.mask(record.Message), record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		out.AddAttrs(maskAttr(attr, h.mask))
		return true
	})
	return h.handler.Handle(ctx, out)
}

// WithAttrs implements slog.Handler.
func (h *maskingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &maskingHandler{handler: h.handler.WithAttrs(maskAttrs(attrs, h.mask)), mask: h.mask}
}

// WithGroup implements slog.Handler.
func (h *maskingHandler) WithGroup(name string) slog.Handler {
	return &maskingHandler{handler: h.handler.WithGroup(name), mask: h.mask}
}

// maskingLogger masks what it passes to a logger that NewLogger did not
// build, such as one that adapts a caller's slog.Logger.
type maskingLogger struct {
	logger Logger
	mask   func(string) string
}

var _ Logger = (*maskingLogger)(nil)

func (l *maskingLogger) Debug(msg string, tags ...slog.Attr) {
	l.logger.Debug(l.mask(msg), maskAttrs(tags, l.mask)...)
}

func (l *maskingLogger) Info(msg string, tags ...slog.Attr) {
	l.logger.Info(l.mask(msg), maskAttrs(tags, l.mask)...)
}

func (l *maskingLogger) Warn(msg string, tags ...slog.Attr) {
	l.logger.Warn(l.mask(msg), maskAttrs(tags, l.mask)...)
}

func (l *maskingLogger) Error(msg string, tags ...slog.Attr) {
	l.logger.Error(l.mask(msg), maskAttrs(tags, l.mask)...)
}

func (l *maskingLogger) Fatal(msg string, tags ...slog.Attr) {
	l.logger.Fatal(l.mask(msg), maskAttrs(tags, l.mask)...)
}

func (l *maskingLogger) Debugf(format string, v ...any) { l.Debug(fmt.Sprintf(format, v...)) }

func (l *maskingLogger) Infof(format string, v ...any) { l.Info(fmt.Sprintf(format, v...)) }

func (l *maskingLogger) Warnf(format string, v ...any) { l.Warn(fmt.Sprintf(format, v...)) }

func (l *maskingLogger) Errorf(format string, v ...any) { l.Error(fmt.Sprintf(format, v...)) }

func (l *maskingLogger) Fatalf(format string, v ...any) { l.Fatal(fmt.Sprintf(format, v...)) }

func (l *maskingLogger) With(attrs ...slog.Attr) Logger {
	return &maskingLogger{logger: l.logger.With(maskAttrs(attrs, l.mask)...), mask: l.mask}
}

func (l *maskingLogger) WithGroup(name string) Logger {
	return &maskingLogger{logger: l.logger.WithGroup(name), mask: l.mask}
}

func (l *maskingLogger) Write(msg string) { l.logger.Write(l.mask(msg)) }

func maskAttrs(attrs []slog.Attr, mask func(string) string) []slog.Attr {
	out := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		out[i] = maskAttr(attr, mask)
	}
	return out
}

// maskAttr masks the text of attr. A value of another kind, such as an
// error, is replaced by its masked text only when masking changes it, so
// other values keep the form the handler gives them.
func maskAttr(attr slog.Attr, mask func(string) string) slog.Attr {
	value := attr.Value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		return slog.String(attr.Key, mask(value.String()))
	case slog.KindGroup:
		return slog.Attr{Key: attr.Key, Value: slog.GroupValue(maskAttrs(value.Group(), mask)...)}
	case slog.KindAny:
		text := fmt.Sprint(value.Any())
		// A text handler writes a byte slice as the text it holds.
		if b, ok := value.Any().([]byte); ok {
			text = string(b)
		}
		if maskedText := mask(text); maskedText != text {
			return slog.String(attr.Key, maskedText)
		}
	case slog.KindBool, slog.KindDuration, slog.KindFloat64, slog.KindInt64,
		slog.KindTime, slog.KindUint64, slog.KindLogValuer:
		// A number, time or flag holds no text, and Resolve leaves no
		// LogValuer.
	}
	return slog.Attr{Key: attr.Key, Value: value}
}
