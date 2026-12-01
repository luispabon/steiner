package oneshot

import (
	"context"
	"strings"
)

func hostCommonDir(ctx context.Context) string {
	for _, entry := range hostGitEnv(ctx) {
		if key, value, ok := strings.Cut(entry, "="); ok && key == "GIT_COMMON_DIR" {
			return value
		}
	}
	return ""
}

func providerCommandEnv(ctx context.Context) []string {
	return HostGitEnv("", commandEnv(ctx))
}
