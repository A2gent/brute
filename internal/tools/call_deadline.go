package tools

import (
	"context"
	"time"
)

type callDeadlineKey struct{}

func WithCallDeadline(ctx context.Context, deadline time.Time) context.Context {
	if current, ok := ctx.Value(callDeadlineKey{}).(time.Time); ok && !deadline.Before(current) {
		return ctx
	}
	return context.WithValue(ctx, callDeadlineKey{}, deadline)
}

func CallDeadline(ctx context.Context) (time.Time, bool) {
	deadline, ok := ctx.Value(callDeadlineKey{}).(time.Time)
	if ctxDeadline, has := ctx.Deadline(); has && (!ok || ctxDeadline.Before(deadline)) {
		return ctxDeadline, true
	}
	return deadline, ok
}
