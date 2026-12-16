package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const usage = `Usage: vindex <command>
  models [visual speech gestures sounds]
  index [-tracks scenes,visual,speech,silence,sounds,gestures] [-interval 2000] [-language es] FILE
  list
  search VIDEO_ID JSON
  serve [-addr 127.0.0.1:8090]`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := execute(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func execute(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Println(usage)
		return nil
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.db.Close()
	defer func() { a.encoder.mu.Lock(); defer a.encoder.mu.Unlock(); a.encoder.stop() }()
	output := json.NewEncoder(os.Stdout)
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "models":
		cmd := a.command(ctx, "models", args[1:]...)
		cmd.Stdout = os.Stdout
		return cmd.Run()
	case "list":
		videos, err := a.list()
		if err != nil {
			return err
		}
		return output.Encode(videos)
	case "search":
		if len(args) != 3 {
			return errors.New(usage)
		}
		var q Query
		dec := json.NewDecoder(strings.NewReader(args[2]))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&q); err != nil {
			return err
		}
		q.ID = args[1]
		matches, err := a.search(ctx, q)
		if err != nil {
			return err
		}
		return output.Encode(matches)
	case "serve", "index":
		lock, err := a.lock()
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = a.recoverJobs(); err != nil {
			return err
		}
		if args[0] == "serve" {
			addr := flags.String("addr", env("VINDEX_ADDR", "127.0.0.1:8090"), "HTTP listen address")
			if err = flags.Parse(args[1:]); err != nil {
				return err
			}
			if flags.NArg() != 0 {
				return errors.New(usage)
			}
			return a.serve(ctx, *addr)
		}
		var o Options
		tracks := flags.String("tracks", strings.Join(allTracks, ","), "Tracks to compute")
		flags.StringVar(&o.Language, "language", "", "Speech language")
		flags.Int64Var(&o.Interval, "interval", 2000, "Sampling interval in milliseconds")
		if err = flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 {
			return errors.New(usage)
		}
		o.Path = flags.Arg(0)
		o.Tracks = strings.Split(*tracks, ",")
		v, err := a.enqueue(o)
		if err != nil {
			return err
		}
		if err = a.process(ctx, v); err != nil {
			return err
		}
		v, err = a.video(v.ID)
		if err != nil {
			return err
		}
		return output.Encode(v)
	default:
		return errors.New(usage)
	}
}
