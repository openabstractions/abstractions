package plug

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// errorWord names a Host error in the words OpenAbstractions' envelope uses:
// not_found, unavailable or unsupported. Any other error is logged as a
// defect and reported as unavailable.
func errorWord(ctx context.Context, method string, err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrUnsupported):
		return "unsupported"
	case errors.Is(err, ErrBusy):
		return "busy"
	case errors.Is(err, ErrUnavailable):
		slog.WarnContext(ctx, "agent plug host unavailable", "method", method, "error", err.Error())
		return "unavailable"
	}
	slog.ErrorContext(ctx, "agent plug host defect", "method", method, "error", err.Error())
	return "unavailable"
}

// hostCall runs one Host method under ctx and returns its result with the
// error mapped onto ErrNotFound, ErrUnavailable or ErrUnsupported. A method
// that has not returned when ctx ends yields ErrUnavailable; a method that
// panics is logged as a defect and also yields ErrUnavailable.
func hostCall[T any](ctx context.Context, method string, call func(context.Context) (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				done <- result{err: fmt.Errorf("panic: %v", recovered)}
			}
		}()
		value, err := call(ctx)
		done <- result{value, err}
	}()
	var zero T
	select {
	case r := <-done:
		switch errorWord(ctx, method, r.err) {
		case "":
			return r.value, nil
		case "not_found":
			return zero, ErrNotFound
		case "unsupported":
			return zero, ErrUnsupported
		case "busy":
			return zero, ErrBusy
		default:
			return zero, ErrUnavailable
		}
	case <-ctx.Done():
		slog.WarnContext(ctx, "agent plug host method outlived its deadline", "method", method)
		return zero, ErrUnavailable
	}
}
