package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/ablescia/tobii4c-linux/internal/sessionbus"
	"github.com/ablescia/tobii4c-linux/internal/tracker"
)

// La finestra usa il tracker in esclusiva. Il bus e i socket restano aperti.
func runWithBus(ctx context.Context, t *tracker.Tracker, bus *sessionbus.Service, log *slog.Logger, display string, offset float64, calibration string) error {
	for ctx.Err() == nil {
		session, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- t.Run(session) }()
		select {
		case err := <-done:
			cancel()
			return err
		case err := <-bus.Errors:
			cancel()
			<-done
			return err
		case <-bus.Requests:
			cancel()
			if err := <-done; err != nil {
				return err
			}
		}
		cmd := exec.CommandContext(ctx, "/proc/self/exe", "calibrate", "-request-timeout", "5s")
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 10 * time.Second
		cmd.Stderr = os.Stderr
		uiErr := cmd.Run()
		if ctx.Err() != nil {
			return nil
		}
		if uiErr != nil {
			log.Error("calibration UI failed", "err", uiErr)
		}
		disp, dErr := loadDisplayArg(display, offset, log)
		blob, bErr := loadCalibrationArg(calibration, log)
		if dErr == nil && bErr == nil {
			t.SetSetup(disp, blob)
		} else {
			log.Error("configuration reload failed", "display", dErr, "calibration", bErr)
		}
		bus.Finished(uiErr == nil && dErr == nil && bErr == nil)
	}
	return nil
}
