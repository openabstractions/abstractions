//go:build !windows

package agentconn

import "context"

func claudeCurrentHelper(context.Context, string) bool { return false }
