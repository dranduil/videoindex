package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testApp(t *testing.T) *App {
	t.Helper()
	root := t.TempDir()
	t.Setenv("VINDEX_DATA", filepath.Join(root, "data"))
	t.Setenv("VINDEX_MEDIA", filepath.Join(root, "media"))
	a, err := openApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.db.Close() })
	if err = os.WriteFile(filepath.Join(a.media, "video.mp4"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestQueue(t *testing.T) {
	a := testApp(t)
	v, err := a.enqueue(Options{Path: "video.mp4", Tracks: []string{"speech", "visual"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.enqueue(Options{Path: "video.mp4", Tracks: []string{"visual", "speech", "speech"}})
	if err != nil || v.ID != second.ID || v.Status != "queued" {
		t.Fatal(second, err)
	}
	if _, err = a.db.Exec("UPDATE videos SET status='running'"); err != nil {
		t.Fatal(err)
	}
	if err = a.recoverJobs(); err != nil {
		t.Fatal(err)
	}
	list, err := a.list()
	if err != nil || len(list) != 1 || list[0].Status != "queued" {
		t.Fatal(list, err)
	}
	if _, err = a.search(context.Background(), Query{ID: v.ID}); err == nil {
		t.Fatal("partial results visible")
	}
	if err = a.ingest(v.ID, strings.NewReader(`{"stage":"probe","duration_ms":1000}`)); err == nil {
		t.Fatal("accepted truncated stream")
	}
	lock, err := a.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if l, err := a.lock(); err == nil {
		l.Close()
		t.Fatal("accepted second writer")
	}
}

func TestInputs(t *testing.T) {
	a := testApp(t)
	if err := os.Symlink(filepath.Join(a.media, "video.mp4"), filepath.Join(a.media, "link.mp4")); err != nil {
		t.Fatal(err)
	}
	for _, o := range []Options{{Path: "../video.mp4"}, {Path: "/etc/passwd"}, {Path: "link.mp4"}, {Path: "video.mp4", Language: "*"}, {Path: "video.mp4", Interval: 100}, {Path: "video.mp4", Tracks: []string{"nope"}}} {
		if _, err := a.enqueue(o); err == nil {
			t.Fatal("invalid input accepted", o)
		}
	}
}

func TestTemporalSearch(t *testing.T) {
	a := testApp(t)
	v, err := a.enqueue(Options{Path: "video.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	stream := `{"stage":"probe","duration_ms":15000,"has_audio":true}
 {"kind":"speech","start_ms":0,"end_ms":5200,"text":"See the café now","words":[{"start_ms":0,"end_ms":200,"text":"See"},{"start_ms":210,"end_ms":400,"text":"the"},{"start_ms":410,"end_ms":760,"text":"café"},{"start_ms":4900,"end_ms":5200,"text":"now"}]}
 {"kind":"gesture","start_ms":1200,"end_ms":1700,"text":"thumb up","confidence":0.85}
 {"kind":"sound","start_ms":2700,"end_ms":3900,"text":"Laughter"}
 {"stage":"done"}`
	if err = a.ingest(v.ID, strings.NewReader(stream)); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("UPDATE videos SET status='ready'"); err != nil {
		t.Fatal(err)
	}
	q := Query{ID: v.ID, Filter: Filter{Kind: "speech", Text: "THE CAFE"}, After: []Condition{
		{Filter: Filter{Kind: "gesture", Text: "thumb up"}, Within: 500},
		{Filter: Filter{Kind: "sound", Text: "laughter"}, Within: 1940},
	}}
	result, err := a.search(context.Background(), q)
	if err != nil || len(result) != 1 {
		t.Fatal(result, err)
	}
	h := result[0]
	if h.Start != 210 || h.End != 760 || len(h.Matches) != 2 || h.ClipStart != 0 || h.ClipEnd != 5900 {
		t.Fatal(h)
	}
	q.After[0].MinDuration = 500
	q.After[0].MinConfidence = 0.85
	q.MinDuration = 550
	if result, err = a.search(t.Context(), q); err != nil || len(result) != 1 {
		t.Fatal("inclusive thresholds", result, err)
	}
	q.MinDuration++
	if result, err = a.search(t.Context(), q); err != nil || len(result) != 0 {
		t.Fatal("duration should apply to the aligned phrase", result, err)
	}
	q.MinDuration--
	q.After[0].MinConfidence = 0.86
	if result, err = a.search(t.Context(), q); err != nil || len(result) != 0 {
		t.Fatal("low confidence gesture should be excluded", result, err)
	}
	q.After[0].MinConfidence = 0
	for _, f := range []Filter{{MinDuration: -1}, {MinConfidence: -0.1}, {MinConfidence: 1.1}, {MinConfidence: 0.7, Kind: "speech"}} {
		if _, err = a.search(t.Context(), Query{ID: v.ID, Filter: f}); err == nil {
			t.Fatal("accepted invalid threshold", f)
		}
	}
	q.After[1].Within--
	result, err = a.search(context.Background(), q)
	if err != nil || len(result) != 0 {
		t.Fatal(result, err)
	}
	if _, err = a.db.Exec("DELETE FROM events"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = a.db.QueryRow("SELECT count(*) FROM phrases").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestAPI(t *testing.T) {
	a := testApp(t)
	handler := a.handler("test-token")
	for _, tc := range []struct {
		method, path, body string
		auth               bool
		status             int
	}{
		{"GET", "/healthz", "", false, 200},
		{"GET", "/v1/videos", "", false, 401},
		{"POST", "/v1/videos", `{"path":"video.mp4","unexpected":true}`, true, 400},
		{"POST", "/v1/videos", `{"path":"video.mp4"}`, true, 202},
		{"GET", "/v1/videos", "", true, 200},
		{"GET", "/v1/videos/missing/clip", "", true, 404},
		{"POST", "/v1/search", `{"video_id":"missing"}`, true, 400},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.auth {
			r.Header.Set("Authorization", "Bearer test-token")
		}
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || !json.Valid(w.Body.Bytes()) {
			t.Fatal(tc, w.Code, w.Body.String())
		}
	}
	t.Setenv("VINDEX_TOKEN", "")
	if err := a.serve(context.Background(), "0.0.0.0:0"); err == nil {
		t.Fatal("public listener accepted without credentials")
	}
}

func TestClipValidation(t *testing.T) {
	a := testApp(t)
	v, err := a.enqueue(Options{Path: "video.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("UPDATE videos SET status='ready',duration=90000"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"start_ms=10&end_ms=5", "start_ms=-1&end_ms=1", "start_ms=0&end_ms=60001", "start_ms=89999&end_ms=90001"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/v1/videos/"+v.ID+"/clip?"+q, nil)
		a.handler("").ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatal(q, w.Code)
		}
	}
}
