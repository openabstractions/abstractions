package win

import "context"

type directoryTitleKey struct{}

// WithDirectoryTitle names the folder picker a request opens. A picker
// without one reads "Choose a folder". It builds on every platform, so
// callers outside the Windows build name their picker the same way.
func WithDirectoryTitle(ctx context.Context, title string) context.Context {
	return context.WithValue(ctx, directoryTitleKey{}, title)
}

// DirectoryTitle is the folder picker's title for ctx.
func DirectoryTitle(ctx context.Context) string {
	if title, ok := ctx.Value(directoryTitleKey{}).(string); ok && title != "" {
		return title
	}
	return "Choose a folder"
}
