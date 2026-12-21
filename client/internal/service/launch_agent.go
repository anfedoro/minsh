package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func launchAgentState(output string, err error) (State, error) {
	if err == nil {
		return parseLaunchctlPrint(output), nil
	}
	// A failed query must not be mistaken for a successful unload.
	if strings.Contains(output, "Could not find service \""+LaunchLabel+"\"") {
		return State{Installed: true, Detail: "not loaded"}, nil
	}
	return State{}, fmt.Errorf("launchctl print: %w", err)
}

func restartLaunchAgent(ctx context.Context, inspect func(context.Context) (State, error), bootout, bootstrap func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	before, err := inspect(ctx)
	if err != nil {
		return err
	}
	if !before.Installed {
		return errors.New("LaunchAgent is not installed")
	}
	wait := func(phase string, ready func(State) bool) error {
		for {
			state, err := inspect(ctx)
			if err != nil {
				return fmt.Errorf("waiting for LaunchAgent to %s: %w", phase, err)
			}
			if ready(state) {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("waiting for LaunchAgent to %s: %w", phase, ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if before.Loaded {
		if err := bootout(ctx); err != nil {
			return err
		}
		// bootout can return while print still shows the outgoing process.
		// Calling start at this point would skip bootstrap entirely.
		if err := wait("unload", func(s State) bool { return !s.Loaded }); err != nil {
			return err
		}
	}
	if err := bootstrap(ctx); err != nil {
		return err
	}
	return wait("start", func(s State) bool {
		return s.Loaded && s.Running && s.PID > 0 && s.PID != before.PID
	})
}
