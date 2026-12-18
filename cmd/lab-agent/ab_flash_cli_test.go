package main

import (
	"context"
	"errors"
	"testing"
)

func TestFinishLocalABFlashCancelsOneShotOnRebootFailure(t *testing.T) {
	t.Run("cancels one-shot when reboot fails", func(t *testing.T) {
		canceled := false
		err := finishLocalABFlash(
			context.Background(),
			false,
			func() error { return errors.New("systemctl reboot failed") },
			func(context.Context) error {
				canceled = true
				return nil
			},
		)
		if err == nil {
			t.Fatal("expected reboot error, got nil")
		}
		if !canceled {
			t.Fatal("CancelSlotBNext was not called after systemctl reboot failed")
		}
	})

	t.Run("no-reboot keeps one-shot armed", func(t *testing.T) {
		rebooted := false
		canceled := false
		err := finishLocalABFlash(
			context.Background(),
			true,
			func() error {
				rebooted = true
				return nil
			},
			func(context.Context) error {
				canceled = true
				return nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rebooted || canceled {
			t.Fatalf("no-reboot should skip reboot (%v) and cancel (%v)", rebooted, canceled)
		}
	})

	t.Run("successful reboot does not cancel one-shot", func(t *testing.T) {
		canceled := false
		err := finishLocalABFlash(
			context.Background(),
			false,
			func() error { return nil },
			func(context.Context) error {
				canceled = true
				return nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if canceled {
			t.Fatal("CancelSlotBNext should not be called when reboot succeeded")
		}
	})
}
