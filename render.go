package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

var (
	errInterval = errors.New("invalid media interval")
	errChanged  = errors.New("source changed or unavailable")
	errBusy     = errors.New("media renderer busy")
	errNoAudio  = errors.New("video has no audio")
)

type Interval struct {
	ID    string `json:"video_id" jsonschema:"Indexed video ID"`
	Start int64  `json:"start_ms" jsonschema:"Start time in milliseconds"`
	End   int64  `json:"end_ms" jsonschema:"Exclusive end time in milliseconds"`
}

type Clip struct {
	Interval
	File  string `json:"file"`
	Bytes int64  `json:"bytes"`
}

func (a *App) render(ctx context.Context, action string, span Interval) (*os.File, error) {
	v, err := a.ready(span.ID)
	if err != nil {
		return nil, err
	}
	maxDuration := int64(60000)
	switch action {
	case "frame":
		if span.Start < 0 || span.Start >= v.Duration {
			return nil, errInterval
		}
		span.End = span.Start + 1
	case "audio":
		if !v.HasAudio {
			return nil, errNoAudio
		}
		maxDuration = 15000
	case "clip":
	default:
		return nil, errors.New("unsupported media operation")
	}
	if span.Start < 0 || span.End <= span.Start || span.End > v.Duration || span.End-span.Start > maxDuration {
		return nil, errInterval
	}
	path, id, err := a.source(v.Options)
	if err != nil || id != v.ID {
		return nil, errChanged
	}
	select {
	case a.clips <- struct{}{}:
		defer func() { <-a.clips }()
	default:
		return nil, errBusy
	}
	f, err := os.CreateTemp("", "vindex-preview-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	run, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := workerCommand(run, "media", action, path, strconv.FormatInt(span.Start, 10), strconv.FormatInt(span.End, 10), f.Name())
	if err = cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s generation failed: %w", action, err)
	}
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return nil, errors.New("requested interval contains no decodable media")
	}
	return os.Open(f.Name())
}

func (a *App) preview(ctx context.Context, action string, span Interval) ([]byte, error) {
	f, err := a.render(ctx, action, span)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const maximum = 2 << 20
	b, err := io.ReadAll(io.LimitReader(f, maximum+1))
	if len(b) > maximum {
		return nil, errors.New("preview exceeds the size limit")
	}
	return b, err
}

func (a *App) export(ctx context.Context, span Interval) (Clip, error) {
	f, err := a.render(ctx, "clip", span)
	if err != nil {
		return Clip{}, err
	}
	defer f.Close()
	folder := filepath.Join(a.data, "clips")
	if err = os.MkdirAll(folder, 0700); err != nil {
		return Clip{}, err
	}
	dest := filepath.Join(folder, fmt.Sprintf("%s-%d-%d.mp4", span.ID, span.Start, span.End))
	tmp, err := os.CreateTemp(folder, ".render-*")
	if err != nil {
		return Clip{}, err
	}
	defer os.Remove(tmp.Name())
	size, copyErr := io.Copy(tmp, f)
	if err = errors.Join(copyErr, tmp.Close()); err != nil {
		return Clip{}, err
	}
	if err = os.Rename(tmp.Name(), dest); err != nil {
		return Clip{}, err
	}
	file, err := filepath.Abs(dest)
	return Clip{Interval: span, File: file, Bytes: size}, err
}

func (a *App) clipCLI(ctx context.Context, args []string) (Clip, error) {
	if len(args) != 3 {
		return Clip{}, errors.New("usage: vindex clip VIDEO_ID START_MS END_MS")
	}
	start, e1 := strconv.ParseInt(args[1], 10, 64)
	end, e2 := strconv.ParseInt(args[2], 10, 64)
	if e1 != nil || e2 != nil {
		return Clip{}, errInterval
	}
	return a.export(ctx, Interval{ID: args[0], Start: start, End: end})
}
