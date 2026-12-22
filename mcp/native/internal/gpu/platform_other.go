//go:build !linux

package gpu

import (
	"context"
	"errors"
)

func run(context.Context, Config, GrantContext, Input) (string, error) {
	return "", errors.New("NVIDIA runner requires Linux")
}
