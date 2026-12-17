//go:build !linux && !darwin && !windows

package main

import (
	"context"
	"errors"
)

var errNoServiceManager = errors.New("this system has no service manager endmin knows; run endmin-cli daemon from its own start-up instead")

func installDaemon([]string) error { return errNoServiceManager }

func uninstallDaemon([]string) error { return errNoServiceManager }

func (s service) possible() bool { return false }

func (s service) installed() bool { return false }

func (s service) startByItself(context.Context) error { return errNoServiceManager }
