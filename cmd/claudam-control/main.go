// Command claudam-control is the control plane (01 §5): it runs on the
// operator's computer under Docker Compose with PostgreSQL, holds the
// desired state, and synchronizes it to the agents.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"claudam/internal/control/app"
	"claudam/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version.Version)
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := app.FromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claudam-control:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	a, err := app.Open(ctx, cfg, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "claudam-control:", err)
		os.Exit(1)
	}
	defer a.Close()
	log.Info("claudam-control started", "version", version.Version, "listen", cfg.Listen, "controller", a.Keys.Inst().ControllerID,
		"epoch", a.Keys.Inst().Epoch)
	if err := a.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "claudam-control:", err)
		os.Exit(1)
	}
}
