//go:build !darwin && !linux

package main

import (
	"errors"
	"os"
)

func availableBytes(*os.File) (int64, error) { return 0, errors.ErrUnsupported }
