package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/client"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/service"
)

func manageService(name string, args []string) error {
	flags := flag.NewFlagSet("endmin-cli daemon "+name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	agentDir, err := resolveAgentDir(*dir)
	if err != nil {
		return err
	}
	svc := service.Daemon{AgentDir: agentDir}
	if name == "install" {
		if err := svc.Enable(context.Background()); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := os.Stat(socketPath(agentDir)); err == nil {
			if err := client.Stop(ctx, dialer(agentDir)); err != nil && !errors.Is(err, syscall.ECONNREFUSED) {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return svc.Start()
	}
	if runtime.GOOS == "windows" {
		if err := stopDaemon(args); err != nil {
			log.Println("no daemon to stop:", err)
		}
	}
	return svc.Uninstall()
}
