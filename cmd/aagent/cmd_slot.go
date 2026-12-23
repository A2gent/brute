package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/A2gent/brute/internal/heavyslot"
	"github.com/spf13/cobra"
)

const slotTimeoutExitCode = 124

func registerSlotCmd(root *cobra.Command) {
	slot := &cobra.Command{Use: "slot", Short: "Share CPU cores between heavy commands of all sessions"}

	var cores int
	var timeout time.Duration
	var label string
	run := &cobra.Command{
		Use:   "run -- command [args]",
		Short: "Wait for free cores, then run a command",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if label == "" {
				label = filepath.Base(args[0])
			}
			code, err := runInSlots(cmd.Context(), args, cores, timeout, label)
			if err != nil {
				return err
			}
			os.Exit(code)
			return nil
		},
	}
	run.Flags().IntVar(&cores, "cores", 2, "Cores the command keeps busy")
	run.Flags().DurationVar(&timeout, "timeout", 0, "Stop the command after this time, counted from its start (0 = no limit)")
	run.Flags().StringVar(&label, "label", "", "Name shown in the status")

	status := &cobra.Command{
		Use:   "status",
		Short: "Show used cores and their holders",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			usage, ok := heavyslot.CurrentUsage()
			if !ok {
				fmt.Fprintln(cmd.OutOrStdout(), "heavy slots are off")
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%d/%d core slots used\n", usage.Used, usage.Total)
			for _, holder := range usage.Holders {
				fmt.Fprintf(cmd.OutOrStdout(), "  %d  %s\n", holder.Cores, holder.Label)
			}
			return nil
		},
	}
	slot.AddCommand(run, status)
	root.AddCommand(slot)
}

func runInSlots(ctx context.Context, args []string, cores int, timeout time.Duration, label string) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	slots, err := heavyslot.AcquireWithMemory(ctx, cores, label)
	if err != nil {
		return 1, fmt.Errorf("no core slot for %s: %w", label, err)
	}
	defer slots.Release()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	command.Env = append(os.Environ(), heavyslot.HeldEnv+"=1")
	configureSlotCommand(command)
	err = command.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		fmt.Fprintf(os.Stderr, "brute slot: %s stopped after its %s limit\n", label, timeout)
		return slotTimeoutExitCode, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return code, nil
		}
		return 1, nil
	}
	return 0, err
}
