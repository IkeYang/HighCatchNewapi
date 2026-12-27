//go:build !linux

package service

import (
	"context"
	"errors"
)

func sourcePipe(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("source_unavailable")
}
