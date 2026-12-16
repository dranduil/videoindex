package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Word struct {
	Text  string `json:"text"`
	Start int64  `json:"start_ms"`
	End   int64  `json:"end_ms"`
}

type Event struct {
	Word
	Kind       string   `json:"kind"`
	Confidence *float64 `json:"confidence,omitempty"`
	Words      []Word   `json:"words,omitempty"`
}

type message struct {
	Event
	Vector   []byte `json:"vector"`
	Stage    string `json:"stage"`
	Error    string `json:"error"`
	Position int64  `json:"position_ms"`
	Duration int64  `json:"duration_ms"`
	Audio    bool   `json:"has_audio"`
}

func workerCommand(ctx context.Context, script string, args ...string) *exec.Cmd {
	python := "python3"
	if _, err := os.Stat(".venv/bin/python"); err == nil {
		python = ".venv/bin/python"
	}
	entry := filepath.Join(env("VINDEX_WORKER", "worker"), script+".py")
	cmd := exec.CommandContext(ctx, env("VINDEX_PYTHON", python), append([]string{entry}, args...)...)
	for _, s := range os.Environ() {
		if !strings.HasPrefix(s, "VINDEX_TOKEN=") {
			cmd.Env = append(cmd.Env, s)
		}
	}
	cmd.Env = append(cmd.Env, "OPENBLAS_NUM_THREADS=1", "OMP_NUM_THREADS=1", "TOKENIZERS_PARALLELISM=false", "HF_HUB_OFFLINE=1", "PYTHONDONTWRITEBYTECODE=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stderr = os.Stderr
	return cmd
}

func (a *App) process(ctx context.Context, v Video) (err error) {
	if v.Status == "ready" {
		return nil
	}
	res, err := a.db.Exec("UPDATE videos SET status='running',stage='starting',position=0 WHERE id=? AND status='queued'", v.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("video is not queued")
	}
	defer func() {
		if err == nil {
			return
		}
		status := "failed"
		if ctx.Err() != nil {
			status = "queued"
		}
		_, saveErr := a.db.Exec("UPDATE videos SET status=?,error=? WHERE id=?", status, err.Error(), v.ID)
		err = errors.Join(err, saveErr)
	}()
	if _, err = a.db.Exec("DELETE FROM events WHERE video=?", v.ID); err != nil {
		return err
	}
	path, id, err := a.source(v.Options)
	if err != nil {
		return err
	}
	if id != v.ID {
		return errors.New("source changed while queued")
	}
	if err = a.analyze(ctx, v, path); err != nil {
		return err
	}
	if _, id, err = a.source(v.Options); err != nil || id != v.ID {
		return errors.New("source changed during indexing")
	}
	_, err = a.db.Exec("UPDATE videos SET status='ready',stage='done',position=duration,error='' WHERE id=?", v.ID)
	return err
}

func (a *App) analyze(ctx context.Context, v Video, path string) error {
	cfg, _ := json.Marshal(v.Options)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := workerCommand(run, "index", path, string(cfg))
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	scanErr := a.ingest(v.ID, output)
	if scanErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if scanErr != nil {
		return scanErr
	}
	return waitErr
}

func (a *App) ingest(id string, r io.Reader) error {
	decoder := json.NewDecoder(r)
	batch := make([]message, 0, 128)
	var duration int64
	done := false
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		tx, err := a.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		stmt, err := tx.Prepare("INSERT INTO events(video,kind,start,end,label,confidence,words,vector) VALUES(?,?,?,?,?,?,?,?)")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, m := range batch {
			words, _ := json.Marshal(m.Words)
			if _, err = stmt.Exec(id, m.Kind, m.Start, m.End, m.Text, m.Confidence, string(words), m.Vector); err != nil {
				return err
			}
		}
		batch = batch[:0]
		return tx.Commit()
	}
	for {
		var m message
		err := decoder.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid worker response: %w", err)
		}
		switch m.Stage {
		case "error":
			return errors.New(m.Error)
		case "probe":
			duration = m.Duration
			_, err = a.db.Exec("UPDATE videos SET duration=?,audio=? WHERE id=?", duration, m.Audio, id)
		case "video", "audio", "parallel", "done":
			if err = flush(); err != nil {
				return err
			}
			done = m.Stage == "done"
			_, err = a.db.Exec("UPDATE videos SET position=?,stage=? WHERE id=?", m.Position, m.Stage, id)
		case "":
			if duration <= 0 || m.Kind == "" || m.Start < 0 || m.End <= m.Start {
				return errors.New("invalid event")
			}
			if m.Kind == "visual" && len(m.Vector) != 768*4 {
				return errors.New("invalid visual vector")
			}
			if m.Start >= duration {
				continue
			}
			m.End = min(duration, m.End)
			batch = append(batch, m)
			if len(batch) == cap(batch) {
				err = flush()
			}
		default:
			return errors.New("unknown stage")
		}
		if err != nil {
			return err
		}
	}
	if !done || duration <= 0 {
		return errors.New("indexing interrupted before completion")
	}
	return flush()
}

type textEncoder struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Reader
}

func (e *textEncoder) stop() {
	if e.cmd != nil {
		e.input.Close()
		e.cmd.Process.Kill()
		e.cmd.Wait()
		e.cmd = nil
	}
}

func (a *App) embed(ctx context.Context, query string) ([]byte, error) {
	e := &a.encoder
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.cmd == nil {
		cmd := workerCommand(context.Background(), "semantic")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err = cmd.Start(); err != nil {
			return nil, err
		}
		e.cmd, e.input, e.output = cmd, stdin, bufio.NewReaderSize(stdout, 8192)
	}
	timeout, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := e.cmd
	stopped := make(chan struct{})
	stop := context.AfterFunc(timeout, func() { cmd.Process.Kill(); close(stopped) })
	err := json.NewEncoder(e.input).Encode(query)
	var line string
	if err == nil {
		line, err = e.output.ReadString('\n')
	}
	if !stop() {
		<-stopped
		err = timeout.Err()
	}
	b, decodeErr := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
	if err != nil || decodeErr != nil || len(b) != 768*4 {
		e.stop()
		return nil, errors.New("visual encoder unavailable, check the visual models and worker log")
	}
	return b, nil
}

var errNotFound = errors.New("video not found")
var errNotReady = errors.New("index is not ready")

func (a *App) ready(id string) (Video, error) {
	v, err := a.video(id)
	if errors.Is(err, sql.ErrNoRows) {
		return v, errNotFound
	}
	if err != nil {
		return v, err
	}
	if v.Status != "ready" {
		return v, errNotReady
	}
	return v, nil
}
