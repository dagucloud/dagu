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

func masked(l Logger, mask func(string) string) Logger {
	app, ok := l.(*appLogger)
	if !ok {
		return l
	}
	return &appLogger{
		logger:         slog.New(&maskingHandler{handler: app.logger.Handler(), mask: mask}),
		guardedHandler: app.guardedHandler,
		quiet:          app.quiet,
		debug:          app.debug,
		mask:           mask,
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
		out.AddAttrs(h.maskAttr(attr))
		return true
	})
	return h.handler.Handle(ctx, out)
}

// WithAttrs implements slog.Handler.
func (h *maskingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		out[i] = h.maskAttr(attr)
	}
	return &maskingHandler{handler: h.handler.WithAttrs(out), mask: h.mask}
}

// WithGroup implements slog.Handler.
func (h *maskingHandler) WithGroup(name string) slog.Handler {
	return &maskingHandler{handler: h.handler.WithGroup(name), mask: h.mask}
}

// maskAttr masks the text of attr. A value of another kind, such as an
// error, is replaced by its masked text only when masking changes it, so
// other values keep the form the handler gives them.
func (h *maskingHandler) maskAttr(attr slog.Attr) slog.Attr {
	value := attr.Value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		return slog.String(attr.Key, h.mask(value.String()))
	case slog.KindGroup:
		group := value.Group()
		out := make([]slog.Attr, len(group))
		for i, member := range group {
			out[i] = h.maskAttr(member)
		}
		return slog.Attr{Key: attr.Key, Value: slog.GroupValue(out...)}
	case slog.KindAny:
		text := fmt.Sprint(value.Any())
		if maskedText := h.mask(text); maskedText != text {
			return slog.String(attr.Key, maskedText)
		}
	case slog.KindBool, slog.KindDuration, slog.KindFloat64, slog.KindInt64,
		slog.KindTime, slog.KindUint64, slog.KindLogValuer:
		// A number, time or flag holds no text, and Resolve leaves no
		// LogValuer.
	}
	return slog.Attr{Key: attr.Key, Value: value}
}
