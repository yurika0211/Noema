package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/yurika0211/Noema/internal/activity"
	"github.com/yurika0211/Noema/internal/decisions"
	"github.com/yurika0211/Noema/internal/transport"
)

func configureProduct(ctx context.Context, stateDir string, srv *transport.Server) error {
	preferences, err := decisions.Open(ctx, stateDir)
	if err != nil {
		return fmt.Errorf("open preferences: %w", err)
	}
	works, err := activity.OpenWithObserver(stateDir, func(id string, at time.Time, kind string) {
		if err := decisions.ObserveActivity(preferences, id, at, kind); err != nil {
			fmt.Fprintln(os.Stderr, "component=activity status=decision_observe_failed")
		}
	})
	if err != nil {
		return fmt.Errorf("open activities: %w", err)
	}
	srv.Activity = works
	srv.Decisions = preferences
	srv.OnChat = func(id string, at time.Time) error { return decisions.ObserveChat(preferences, id, at) }
	srv.Probe = os.Getenv("NOEMA_MODE") == "probe"
	return nil
}
