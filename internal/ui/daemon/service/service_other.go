//go:build !linux && !darwin && !windows

package service

import (
	"context"
	"errors"
)

var errNoServiceManager = errors.New("this system has no service manager endmin knows; run endmin-cli daemon from its own start-up instead")

func (s Daemon) Start() error { return errNoServiceManager }

func (s Daemon) Uninstall() error { return errNoServiceManager }

func (s Daemon) Possible() bool { return false }

func (s Daemon) Installed() bool { return false }

func (s Daemon) Enable(context.Context) error { return errNoServiceManager }
