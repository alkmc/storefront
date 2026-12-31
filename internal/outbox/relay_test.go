package outbox

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

const (
	// epsilon is the timing slack used to pin exact backoff deadlines.
	epsilon = 100 * time.Millisecond
	// testBatchSize is the count fakeDrainer reports as a full claim.
	testBatchSize = 5
)

var (
	errDrain = errors.New("drain failed")
	noLog    = slog.New(slog.DiscardHandler)
)

func TestRelay_Run(t *testing.T) {
	t.Run("StandardPolling", func(t *testing.T) {
		fd := &fakeDrainer{batchSizes: []int{0, 0}}
		cfg := testConfig()
		runRelay(t, fd, &fakeListener{}, &fakePublisher{}, cfg, func(t *testing.T) {
			synctest.Wait()
			assertDrainCalls(t, fd, 1)

			synctest.Sleep(cfg.PollInterval)
			assertDrainCalls(t, fd, 2)
		})
	})

	t.Run("FullBatch", func(t *testing.T) {
		fd := &fakeDrainer{batchSizes: []int{testBatchSize, testBatchSize, 0}}
		runRelay(t, fd, &fakeListener{}, &fakePublisher{}, testConfig(), func(t *testing.T) {
			// Full batches re-drain immediately: all 3 land before settle, no sleep.
			synctest.Wait()
			assertDrainCalls(t, fd, 3)
		})
	})

	t.Run("Wakeup", func(t *testing.T) {
		fd := &fakeDrainer{batchSizes: []int{0, 0}}
		fl := &fakeListener{}
		cfg := testConfig()
		runRelay(t, fd, fl, &fakePublisher{}, cfg, func(t *testing.T) {
			synctest.Wait()
			assertDrainCalls(t, fd, 1)

			// A NOTIFY mid-wait re-drains well before the poll tick.
			synctest.Sleep(cfg.PollInterval / 4)
			fl.wake <- struct{}{}
			synctest.Wait()
			assertDrainCalls(t, fd, 2)
		})
	})

	t.Run("WakeupErrorFallsBackToSleep", func(t *testing.T) {
		fd := &fakeDrainer{}
		fl := &fakeListener{failures: 1}
		cfg := testConfig()
		runRelay(t, fd, fl, &fakePublisher{}, cfg, func(t *testing.T) {
			synctest.Wait()
			assertDrainCalls(t, fd, 1)

			// The broken wait does not hot-loop: the next drain still lands one tick later.
			synctest.Sleep(cfg.PollInterval - epsilon)
			assertDrainCalls(t, fd, 1)
			synctest.Sleep(epsilon)
			assertDrainCalls(t, fd, 2)
		})
	})

	t.Run("ExponentialBackoff", func(t *testing.T) {
		fd := &fakeDrainer{errs: []error{errDrain, errDrain, nil, errDrain}}
		cfg := testConfig()
		runRelay(t, fd, &fakeListener{}, &fakePublisher{}, cfg, func(t *testing.T) {
			synctest.Wait()
			assertDrainCalls(t, fd, 1)

			synctest.Sleep(minBackoff - epsilon)
			assertDrainCalls(t, fd, 1)
			synctest.Sleep(epsilon)
			assertDrainCalls(t, fd, 2)

			synctest.Sleep(2*minBackoff - epsilon)
			assertDrainCalls(t, fd, 2)
			synctest.Sleep(epsilon)
			assertDrainCalls(t, fd, 3)

			synctest.Sleep(cfg.PollInterval)
			assertDrainCalls(t, fd, 4)

			synctest.Sleep(minBackoff)
			assertDrainCalls(t, fd, 5)
		})
	})

	t.Run("BackoffCap", func(t *testing.T) {
		fd := &fakeDrainer{errs: slices.Repeat([]error{errDrain}, 6)}
		cfg := testConfig()
		runRelay(t, fd, &fakeListener{}, &fakePublisher{}, cfg, func(t *testing.T) {
			// 1st poll (fail) -> wait 1s
			synctest.Wait()
			// 2nd poll (fail) -> wait 2s
			synctest.Sleep(minBackoff)
			// 3rd poll (fail) -> wait 4s
			synctest.Sleep(minBackoff * 2)
			// 4th poll (fail) -> wait 8s
			synctest.Sleep(minBackoff * 4)
			// 5th poll (fail) -> wait is capped at maxBackoff
			synctest.Sleep(minBackoff * 8)
			// 6th poll (fail) -> wait is capped at maxBackoff
			synctest.Sleep(maxBackoff)

			assertDrainCalls(t, fd, 6)

			// Wait after the 6th poll should be capped at maxBackoff
			synctest.Sleep(maxBackoff - epsilon)
			assertDrainCalls(t, fd, 6)

			synctest.Sleep(epsilon)
			assertDrainCalls(t, fd, 7)
		})
	})

	t.Run("BackoffIgnoresWakeup", func(t *testing.T) {
		fd := &fakeDrainer{errs: []error{errDrain}}
		fl := &fakeListener{}
		cfg := testConfig()
		runRelay(t, fd, fl, &fakePublisher{}, cfg, func(t *testing.T) {
			synctest.Wait()
			assertDrainCalls(t, fd, 1)

			// The failed drain backs off on a plain timer and never touches the NOTIFY listener.
			synctest.Sleep(minBackoff - epsilon)
			if got := fl.callCount(); got != 0 {
				t.Errorf("Await calls during backoff = %d, want 0", got)
			}
			assertDrainCalls(t, fd, 1)
			synctest.Sleep(epsilon)
			assertDrainCalls(t, fd, 2)
		})
	})

	t.Run("ConnectBackoff", func(t *testing.T) {
		fd := &fakeDrainer{}
		pub := &fakePublisher{connectFailures: 2}
		cfg := testConfig()
		runRelay(t, fd, &fakeListener{}, pub, cfg, func(t *testing.T) {
			synctest.Wait()
			assertConnectCalls(t, pub, 1)
			assertDrainCalls(t, fd, 0)

			synctest.Sleep(minBackoff - epsilon)
			assertConnectCalls(t, pub, 1)
			synctest.Sleep(epsilon)
			assertConnectCalls(t, pub, 2)

			synctest.Sleep(2*minBackoff - epsilon)
			assertConnectCalls(t, pub, 2)
			synctest.Sleep(epsilon)
			assertConnectCalls(t, pub, 3)
			assertDrainCalls(t, fd, 1)
		})
	})

	t.Run("BrokerCallsTimeOut", func(t *testing.T) {
		fd := &fakeDrainer{batchSizes: []int{1}}
		pub := &fakePublisher{}
		cfg := testConfig()
		runRelay(t, fd, &fakeListener{}, pub, cfg, func(t *testing.T) {
			want := time.Now().Add(cfg.PublishTimeout)
			synctest.Wait()

			if !pub.connectDeadline.Equal(want) {
				t.Errorf("connect deadline = %v, want %v", pub.connectDeadline, want)
			}
			if !pub.publishDeadline.Equal(want) {
				t.Errorf("publish deadline = %v, want %v", pub.publishDeadline, want)
			}
		})
	})

	t.Run("FullClaimWithErrorBacksOff", func(t *testing.T) {
		fd := &fakeDrainer{batchSizes: []int{testBatchSize}}
		pub := &fakePublisher{failAfter: 2} // first 2 succeed, the rest fail
		runRelay(t, fd, &fakeListener{}, pub, testConfig(), func(t *testing.T) {
			synctest.Wait()
			assertDrainCalls(t, fd, 1)
			assertPublishCalls(t, pub, 1)
		})
	})

	t.Run("GracefulShutdown", func(t *testing.T) {
		fd := &fakeDrainer{batchSizes: []int{0}}
		cfg := testConfig()
		cfg.PollInterval = 10 * time.Second

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			done := make(chan error, 1)

			fl := &fakeListener{wake: make(chan struct{})}
			r := testRelay(fd, fl, &fakePublisher{}, cfg, noLog)
			go func() {
				done <- r.Run(ctx)
			}()

			synctest.Wait()
			assertDrainCalls(t, fd, 1)

			cancel()

			select {
			case err := <-done:
				if err != nil {
					t.Errorf("expected nil error on shutdown, got %v", err)
				}
			case <-time.After(1 * time.Second):
				t.Fatal("relay did not shut down within 1s")
			}

			if got := fl.closes.callCount(); got != 1 {
				t.Errorf("listener Close calls on shutdown = %d, want 1", got)
			}
		})
	})

	t.Run("ShutdownMidDrainLogsNothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			r := testRelay(blockingDrainer{}, &fakeListener{}, &fakePublisher{}, testConfig(), log)
			if err := r.Run(ctx); err != nil {
				t.Errorf("run = %v, want nil on shutdown", err)
			}
			if logs.Len() > 0 {
				t.Errorf("shutdown logged %s", logs.String())
			}
		})
	})
}

func testConfig() Config {
	return Config{PollInterval: 5 * time.Second, PublishTimeout: 5 * time.Second}
}

// testRelay builds a Relay on a fake store, which New does not accept.
func testRelay(store drainer, listener waiter, pub publisher, cfg Config, log *slog.Logger) *Relay {
	return new(Relay{store: store, listener: listener, publisher: pub, cfg: cfg, log: log})
}

// runRelay runs body in a synctest bubble with a started relay and a cancelable ctx.
func runRelay(
	t *testing.T, fd *fakeDrainer, fl *fakeListener, pub *fakePublisher, cfg Config, body func(*testing.T),
) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		// A select on a channel made outside the bubble is not durably blocking and hangs synctest.Wait.
		fl.wake = make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := testRelay(fd, fl, pub, cfg, noLog)
		go func() { _ = r.Run(ctx) }()
		body(t)
	})
}

func assertDrainCalls(t *testing.T, fd *fakeDrainer, want int64) {
	t.Helper()
	if got := fd.callCount(); got != want {
		t.Errorf("DrainBatch calls = %d, want %d", got, want)
	}
}

func assertConnectCalls(t *testing.T, pub *fakePublisher, want int64) {
	t.Helper()
	if got := pub.connects.callCount(); got != want {
		t.Errorf("connect calls = %d, want %d", got, want)
	}
}

func assertPublishCalls(t *testing.T, pub *fakePublisher, want int64) {
	t.Helper()
	if got := pub.callCount(); got != want {
		t.Errorf("publish calls = %d, want %d", got, want)
	}
}
