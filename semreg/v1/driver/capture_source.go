package driver

import (
	"context"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/internal/capturescope"
)

// OncePerCapture wraps a retained source of immutable snapshots. Create the
// wrapper once and share it among the member readers that project the source.
// In a tree capture's native observation loop, forward the reader's context.
// Calls for one driver instance and generation share the first returned value
// and error. Cancellation before evaluation returns the context error without
// invoking the source. Cancellation after a result is available leaves that
// result shared. Calls outside the native loop evaluate the source normally.
func OncePerCapture[T any](source func(context.Context) (T, error)) func(context.Context) (T, error) {
	return capturescope.Wrap(source)
}
