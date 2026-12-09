package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"telltale/internal/features/notify"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "notify":
		err = runNotify(args)
	case "clear":
		err = runClear(args)
	case "status":
		err = runStatus(args)
	case "-h", "--help", "help":
		usage()
		return
	default:
		err = fmt.Errorf("unknown subcommand %q", sub)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "telltale: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "Usage: telltale <notify|clear|status> [flags]")
}

func runNotify(args []string) error {
	fs := flag.NewFlagSet("notify", flag.ContinueOnError)
	event := fs.String("event", "", "event name (e.g. ai.waiting)")
	key := fs.String("key", "", "deduplication key")
	summary := fs.String("summary", "", "optional summary text")
	urgency := fs.String("urgency", "", "urgency (low|normal|critical)")
	sock := fs.String("socket", "", "unix socket path override")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return sendRequest(*sock, notify.Request{
		Action:  notify.ActionNotify,
		Event:   *event,
		Key:     *key,
		Summary: *summary,
		Urgency: *urgency,
	})
}

func runClear(args []string) error {
	fs := flag.NewFlagSet("clear", flag.ContinueOnError)
	key := fs.String("key", "", "notification key to clear")
	all := fs.Bool("all", false, "clear all active notifications")
	sock := fs.String("socket", "", "unix socket path override")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *all {
		return sendRequest(*sock, notify.Request{Action: notify.ActionClearAll})
	}
	if *key == "" {
		return fmt.Errorf("either --key or --all must be specified")
	}
	return sendRequest(*sock, notify.Request{
		Action: notify.ActionClear,
		Key:    *key,
	})
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	sock := fs.String("socket", "", "unix socket path override")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sockPath, err := notify.ResolveSocketPath(*sock, os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resp, err := notify.Send(ctx, sockPath, notify.Request{Action: notify.ActionStatus})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("daemon error: %s", resp.Error)
	}
	fmt.Printf("active_count=%d\n", resp.ActiveCount)
	return nil
}

func sendRequest(sockOverride string, req notify.Request) error {
	sockPath, err := notify.ResolveSocketPath(sockOverride, os.Getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resp, err := notify.Send(ctx, sockPath, req)
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("daemon error: %s", resp.Error)
	}
	return nil
}
