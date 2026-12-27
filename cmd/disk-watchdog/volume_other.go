//go:build !darwin && !linux

package main

import "os"

func availableBytes(*os.File) (int64, error) { return 0, os.ErrInvalid }
