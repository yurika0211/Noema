package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/yurika0211/Noema/internal/activity"
	"github.com/yurika0211/Noema/internal/approval"
	"github.com/yurika0211/Noema/internal/calls"
	"github.com/yurika0211/Noema/internal/decisions"
	"github.com/yurika0211/Noema/internal/transport"
)

func configureProduct(ctx context.Context, stateDir string, srv *transport.Server) error {
	preferences, err := decisions.Open(ctx, stateDir)
	if err != nil {
		return fmt.Errorf("open preferences: %w", err)
	}
	observe := func(id string, at time.Time, kind string) {
		if err := decisions.ObserveActivity(preferences, id, at, kind); err != nil {
			fmt.Fprintln(os.Stderr, "component=activity status=decision_observe_failed")
		}
	}
	stories, err := approval.OpenWithObserver(stateDir, observe)
	if err != nil {
		return fmt.Errorf("open story review: %w", err)
	}
	srv.Stories = stories
	srv.OnErase = func(session string) error {
		if err := stories.CancelSession(session); err != nil {
			return err
		}
		return decisions.ForgetInvitations(preferences, session)
	}
	srv.Calls = calls.Open(ctx, preferences)
	works, err := activity.OpenWithObserver(stateDir, observe)
	if err != nil {
		return fmt.Errorf("open activities: %w", err)
	}
	srv.Activity = works
	srv.Decisions = preferences
	srv.Relationship = func() string { return decisions.Mode(preferences) }
	srv.OnSessionChat = func(id, session string, at time.Time) error {
		return decisions.ObserveSessionChat(preferences, id, session, at)
	}
	srv.Probe = os.Getenv("NOEMA_MODE") == "probe"
	return nil
}
