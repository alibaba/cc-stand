package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

func runInitMemory(args []string) {
	fs := flag.NewFlagSet("init-memory", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	sinceRaw := fs.String("since", "", `history start time, e.g. "2026-06-08 00:00:00"`)
	enableDream := fs.Bool("enable-dream", false, "enable automatic nightly dream in config")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, `usage: cc-stand init-memory <subscription_id> --since "2026-06-08 00:00:00" [--enable-dream]`)
		os.Exit(2)
	}
	var since time.Time
	if *sinceRaw != "" {
		t, err := parseCLIWallTime(*sinceRaw)
		if err != nil {
			log.Fatal(err)
		}
		since = t
	}
	cfg, engine := mustEngine(*configPath)
	defer engine.Store().Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	res, err := engine.InitMemory(ctx, fs.Arg(0), bridge.MemoryInitOptions{Since: since, EnableDream: *enableDream})
	if err != nil {
		drainUsageBeforeExit(engine.Store())
		log.Fatal(err)
	}
	if *enableDream {
		cfg.Runtime.DreamEnabled = true
		if err := dingconfig.Save(*configPath, cfg); err != nil {
			drainUsageBeforeExit(engine.Store())
			log.Fatal(err)
		}
		res.DreamEnabled = true
	}
	printJSON(res)
	if res.Status == bridge.MemoryInitPartial {
		fmt.Fprintln(os.Stderr, "初始化未完成：已拉取的消息已落盘。保持相同 --since 再次运行 init-memory 可从断点续拉。")
	}
}

func runDream(args []string) {
	fs := flag.NewFlagSet("dream", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	dateRaw := fs.String("date", "", "natural day, YYYY-MM-DD")
	dryRun := fs.Bool("dry-run", false, "only print diff without writing files")
	all := fs.Bool("all", false, "run for all enabled subscriptions")
	_ = fs.Parse(args)
	var date time.Time
	if *dateRaw != "" {
		t, err := time.ParseInLocation("2006-01-02", *dateRaw, time.Local)
		if err != nil {
			log.Fatal(err)
		}
		date = t
	}
	_, engine := mustEngine(*configPath)
	defer engine.Store().Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	opts := bridge.DreamOptions{Date: date, DryRun: *dryRun}
	if *all {
		res, err := engine.DreamAll(ctx, opts)
		if err != nil {
			drainUsageBeforeExit(engine.Store())
			log.Fatal(err)
		}
		printJSON(res)
		for _, result := range res {
			if !dreamRunSuccessful(result.Status) {
				drainUsageBeforeExit(engine.Store())
				os.Exit(1)
			}
		}
		return
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: cc-stand dream <subscription_id> [--date YYYY-MM-DD] [--dry-run]\n       cc-stand dream --all [--date YYYY-MM-DD] [--dry-run]")
		os.Exit(2)
	}
	res, err := engine.Dream(ctx, fs.Arg(0), opts)
	if err != nil {
		drainUsageBeforeExit(engine.Store())
		log.Fatal(err)
	}
	printJSON(res)
	if !dreamRunSuccessful(res.Status) {
		drainUsageBeforeExit(engine.Store())
		os.Exit(1)
	}
}

func dreamRunSuccessful(status bridge.DreamRunStatus) bool {
	return status == bridge.DreamStatusCommitted || status == bridge.DreamStatusNoOp || status == bridge.DreamStatusDryRun
}

func parseCLIWallTime(raw string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid time %q", raw)
}

func printJSON(v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(data))
}
