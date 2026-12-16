//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package ai

import "context"

func (*clockoliGenericScan) sqlite(context.Context, genericAIProvider) error {
	return errGenericSource
}
