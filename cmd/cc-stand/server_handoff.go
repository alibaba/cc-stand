package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// errHandoffTimeout is returned when the in-process wait for the listen
// address to free up exhausts its budget. Callers must translate it into
// exitCodeAddrInUse so the original rc=3 semantics stay available for human
// intervention (SVIP-1).
var errHandoffTimeout = errors.New("port handoff wait timed out")

// incumbentProbe describes whoever currently holds the listen address.
type incumbentProbe struct {
	Healthy bool   // a live cc-stand answered /api/health
	Banner  string // e.g. "cc-stand v2.5.1 (pid 123)"; empty when unknown
}

// handoffOptions parameterises waitForPortHandoff. Production uses
// defaultHandoffOptions; tests inject small delays and fake probes/listeners.
type handoffOptions struct {
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	TotalWait      time.Duration
	ProbeTimeout   time.Duration
	Probe          func(addr string, timeout time.Duration) incumbentProbe
	Listen         func(addr string) (net.Listener, error)
}

func defaultHandoffOptions(totalWait time.Duration) handoffOptions {
	return handoffOptions{
		InitialBackoff: 2 * time.Second,
		MaxBackoff:     30 * time.Second,
		TotalWait:      totalWait,
		ProbeTimeout:   2 * time.Second,
		Probe:          probeHandoffIncumbent,
		Listen: func(addr string) (net.Listener, error) {
			return net.Listen("tcp", addr)
		},
	}
}

// probeHandoffIncumbent asks the current holder of addr whether it is a live
// cc-stand server. /api/health is the liveness signal (it bypasses Store and
// engine locks, so even a wedged-but-alive cc-stand answers); /api/status
// enriches the result with a version/pid banner. Best effort only: the caller
// already knows the bind failed and waits either way.
func probeHandoffIncumbent(addr string, timeout time.Duration) incumbentProbe {
	probe := incumbentProbe{}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(localServerURL(addr) + "/api/health")
	if err != nil {
		return probe
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return probe
	}
	probe.Healthy = true
	probe.Banner = probeExistingServerWithin(addr, timeout)
	return probe
}

// waitForPortHandoff waits for the holder of addr to release it and takes the
// address over in-process, instead of exiting and relying on whatever restart
// semantics an external supervisor happens to have (SVIP-1: user watchdogs
// that restart on any exit code churned on rc=3 for 40-90 minutes per
// upgrade).
//
// Each attempt re-probes the incumbent before sleeping: a healthy cc-stand is
// logged with its version at Info; an unresponsive or foreign holder (possibly
// a dying zombie keeping the port) is logged at Warn. Bind retries back off
// 2s → 4s → … capped at MaxBackoff. ctx cancel returns ctx.Err() immediately;
// exhausting TotalWait returns errHandoffTimeout.
func waitForPortHandoff(ctx context.Context, addr string, opts handoffOptions) (net.Listener, error) {
	started := time.Now()
	deadline := started.Add(opts.TotalWait)
	backoff := opts.InitialBackoff
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		incumbent := opts.Probe(addr, opts.ProbeTimeout)
		if incumbent.Healthy {
			banner := incumbent.Banner
			if banner == "" {
				banner = "cc-stand"
			}
			slog.Info("listen address held by a healthy cc-stand, waiting to take over",
				"addr", addr, "incumbent", banner, "attempt", attempt,
				"waited", time.Since(started).Truncate(time.Second),
				"budget", opts.TotalWait)
		} else {
			slog.Warn("listen address held without a healthy cc-stand answer, waiting for the holder to release it (possibly a dying process)",
				"addr", addr, "attempt", attempt,
				"waited", time.Since(started).Truncate(time.Second),
				"budget", opts.TotalWait)
		}
		wait := backoff
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		if wait <= 0 {
			return nil, fmt.Errorf("%w: still cannot bind %s after %s", errHandoffTimeout, addr, time.Since(started).Truncate(time.Second))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		if ln, err := opts.Listen(addr); err == nil {
			slog.Info("took over listen address from the previous holder",
				"addr", addr, "attempts", attempt,
				"waited", time.Since(started).Truncate(time.Second))
			return ln, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: still cannot bind %s after %s", errHandoffTimeout, addr, time.Since(started).Truncate(time.Second))
		}
		backoff *= 2
		if backoff > opts.MaxBackoff {
			backoff = opts.MaxBackoff
		}
	}
}
