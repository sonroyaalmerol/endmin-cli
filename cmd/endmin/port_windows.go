package main

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

func portTaken(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, windows.WSAEADDRINUSE)
}
