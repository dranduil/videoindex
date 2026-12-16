package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func parse(w http.ResponseWriter, r *http.Request, value any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		fail(w, 400, err)
		return false
	}
	if dec.Decode(new(any)) != io.EOF {
		fail(w, 400, errors.New("expected one JSON object"))
		return false
	}
	return true
}

func (a *App) clip(w http.ResponseWriter, r *http.Request) {
	v, err := a.ready(r.PathValue("id"))
	if err != nil {
		fail(w, 404, err)
		return
	}
	start, e1 := strconv.ParseInt(r.URL.Query().Get("start_ms"), 10, 64)
	end, e2 := strconv.ParseInt(r.URL.Query().Get("end_ms"), 10, 64)
	if e1 != nil || e2 != nil || start < 0 || end <= start || end > v.Duration || end-start > 60000 {
		fail(w, 400, errors.New("provide a valid interval up to 60000 ms"))
		return
	}
	path, id, err := a.source(v.Options)
	if err != nil || id != v.ID {
		fail(w, 409, errors.New("source changed or unavailable"))
		return
	}
	select {
	case a.clips <- struct{}{}:
		defer func() { <-a.clips }()
	default:
		fail(w, 429, errors.New("clip exporter busy"))
		return
	}
	out, err := os.CreateTemp("", "vindex-*.mp4")
	if err != nil {
		fail(w, 500, errors.New("temporary storage unavailable"))
		return
	}
	defer os.Remove(out.Name())
	out.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	cmd := a.command(ctx, "media", path, strconv.FormatInt(start, 10), strconv.FormatInt(end, 10), out.Name())
	if err = cmd.Run(); err != nil {
		fail(w, 500, errors.New("clip generation failed"))
		return
	}
	f, err := os.Open(out.Name())
	if err != nil {
		fail(w, 500, errors.New("clip unavailable"))
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, r, "clip.mp4", time.Time{}, f)
}

func (a *App) handler(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /v1/videos", func(w http.ResponseWriter, r *http.Request) {
		result, err := a.list()
		if err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, result)
	})
	mux.HandleFunc("GET /v1/videos/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.video(r.PathValue("id"))
		if err != nil {
			fail(w, 404, errors.New("video not found"))
			return
		}
		writeJSON(w, 200, v)
	})
	mux.HandleFunc("POST /v1/videos", func(w http.ResponseWriter, r *http.Request) {
		var o Options
		if !parse(w, r, &o) {
			return
		}
		v, err := a.enqueue(o)
		if err != nil {
			fail(w, 400, err)
			return
		}
		status := 202
		if v.Status == "ready" {
			status = 200
		}
		writeJSON(w, status, v)
	})
	mux.HandleFunc("POST /v1/search", func(w http.ResponseWriter, r *http.Request) {
		var q Query
		if !parse(w, r, &q) {
			return
		}
		matches, err := a.search(r.Context(), q)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, matches)
	})
	mux.HandleFunc("GET /v1/videos/{id}/clip", a.clip)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if token != "" && r.URL.Path != "/healthz" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, 401, errors.New("valid bearer token required"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *App) serve(ctx context.Context, addr string) error {
	token := os.Getenv("VINDEX_TOKEN")
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if !net.ParseIP(host).IsLoopback() && host != "localhost" && len(token) < 24 {
		return errors.New("set VINDEX_TOKEN with at least 24 characters for a non-loopback listener")
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	srv := http.Server{Handler: a.handler(token), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 5 * time.Minute, IdleTimeout: 60 * time.Second}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); a.queue(run) }()
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(listener) }()
	select {
	case <-ctx.Done():
		cancel()
		shut, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		err = srv.Shutdown(shut)
		if err != nil {
			srv.Close()
		}
	case err = <-stopped:
		cancel()
	}
	<-done
	return err
}
