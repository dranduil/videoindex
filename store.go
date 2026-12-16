package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type Options struct {
	Path     string   `json:"path" jsonschema:"Existing file path relative to the media directory."`
	Tracks   []string `json:"tracks,omitempty" jsonschema:"Optional groups. Choose scenes, visual, speech, silence, sounds and gestures. Omit for all six."`
	Interval int64    `json:"interval_ms,omitempty" jsonschema:"Nominal image sampling interval in milliseconds. Default 2000. Range 250 to 60000."`
	Language string   `json:"language,omitempty" jsonschema:"Short speech language code. Omit to detect language per segment on multilingual recordings."`
}

type Video struct {
	ID string `json:"id"`
	Options
	Status   string `json:"status"`
	Stage    string `json:"stage"`
	Duration int64  `json:"duration_ms"`
	Position int64  `json:"position_ms"`
	HasAudio bool   `json:"has_audio"`
	Events   int    `json:"events"`
	Error    string `json:"error,omitempty"`
	Created  int64  `json:"created_at"`
}

type App struct {
	db          *sql.DB
	data, media string
	encoder     textEncoder
	clips       chan struct{}
}

var allTracks = []string{"scenes", "visual", "speech", "silence", "sounds", "gestures"}
var language = regexp.MustCompile(`^[a-z]{2,3}$`)

const schema = `
CREATE TABLE IF NOT EXISTS videos (
 id TEXT PRIMARY KEY, options TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'queued',
 stage TEXT NOT NULL DEFAULT 'pending', duration INTEGER NOT NULL DEFAULT 0,
 position INTEGER NOT NULL DEFAULT 0, audio INTEGER NOT NULL DEFAULT 0,
 error TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS queue ON videos(status, created);
CREATE TABLE IF NOT EXISTS events (
 id INTEGER PRIMARY KEY, video TEXT NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
 kind TEXT NOT NULL, start INTEGER NOT NULL, end INTEGER NOT NULL, label TEXT NOT NULL,
 confidence REAL, words TEXT NOT NULL, vector BLOB
);
CREATE INDEX IF NOT EXISTS timeline ON events(video,start);
CREATE INDEX IF NOT EXISTS by_kind ON events(video,kind,start);
CREATE VIRTUAL TABLE IF NOT EXISTS phrases USING fts4(label,tokenize=unicode61);
CREATE TRIGGER IF NOT EXISTS add_phrase AFTER INSERT ON events WHEN new.kind != 'visual'
 BEGIN INSERT INTO phrases(docid,label) VALUES(new.id,new.label); END;
CREATE TRIGGER IF NOT EXISTS remove_phrase AFTER DELETE ON events WHEN old.kind != 'visual'
 BEGIN DELETE FROM phrases WHERE docid=old.id; END;
`

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func openApp() (*App, error) {
	data := env("VINDEX_DATA", "data")
	media := env("VINDEX_MEDIA", "media")
	if err := os.MkdirAll(data, 0750); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(media, 0750); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(data, "index.sqlite"))
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_busy_timeout=10000&_journal_mode=WAL&_foreign_keys=on&_synchronous=NORMAL"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(5)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &App{db: db, data: data, media: media, clips: make(chan struct{}, 1)}, nil
}

func (a *App) lock() (*os.File, error) {
	f, e := os.OpenFile(filepath.Join(a.data, "index.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, fmt.Errorf("indexer busy, submit through the running API: %w", e)
	}
	return f, nil
}

func normalize(o *Options) error {
	if !filepath.IsLocal(o.Path) || o.Path == "." {
		return errors.New("path must be relative to the media directory")
	}
	o.Path = filepath.Clean(o.Path)
	if o.Interval == 0 {
		o.Interval = 2000
	}
	if o.Interval < 250 || o.Interval > 60000 {
		return errors.New("interval_ms must be 250 to 60000")
	}
	if o.Language != "" && !language.MatchString(o.Language) {
		return errors.New("language must be a lowercase language code")
	}
	if len(o.Tracks) == 0 {
		o.Tracks = slices.Clone(allTracks)
	}
	for _, t := range o.Tracks {
		if !slices.Contains(allTracks, t) {
			return fmt.Errorf("unknown track %q", t)
		}
	}
	slices.Sort(o.Tracks)
	o.Tracks = slices.Compact(o.Tracks)
	return nil
}

func (a *App) source(o Options) (string, string, error) {
	if err := normalize(&o); err != nil {
		return "", "", err
	}
	root, err := filepath.Abs(a.media)
	if err != nil {
		return "", "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", err
	}
	full := filepath.Join(root, o.Path)
	actual, err := filepath.EvalSymlinks(full)
	if err != nil || actual != full {
		return "", "", errors.New("source not found or is a symlink")
	}
	st, err := os.Stat(full)
	if err != nil || !st.Mode().IsRegular() {
		return "", "", errors.New("source must be a regular file")
	}
	cfg, _ := json.Marshal(o)
	hash := sha256.Sum256([]byte(fmt.Sprintf("v1:%s:%d:%d", cfg, st.Size(), st.ModTime().UnixNano())))
	return full, fmt.Sprintf("%x", hash[:16]), nil
}

func (a *App) enqueue(o Options) (Video, error) {
	if err := normalize(&o); err != nil {
		return Video{}, err
	}
	_, id, err := a.source(o)
	if err != nil {
		return Video{}, err
	}
	config, _ := json.Marshal(o)
	_, err = a.db.Exec(`INSERT INTO videos(id,options,created) VALUES(?,?,?)
 ON CONFLICT(id) DO UPDATE SET status='queued',stage='pending',position=0,error='',created=excluded.created WHERE videos.status='failed'`, id, string(config), time.Now().Unix())
	if err != nil {
		return Video{}, err
	}
	return a.video(id)
}

const selection = `SELECT id,options,status,stage,duration,position,audio,error,created,(SELECT count(*) FROM events WHERE video=videos.id) FROM videos`

func readVideo(row interface{ Scan(...any) error }) (Video, error) {
	var v Video
	var config string
	err := row.Scan(&v.ID, &config, &v.Status, &v.Stage, &v.Duration, &v.Position, &v.HasAudio, &v.Error, &v.Created, &v.Events)
	if err == nil {
		err = json.Unmarshal([]byte(config), &v.Options)
	}
	return v, err
}

func (a *App) video(id string) (Video, error) {
	return readVideo(a.db.QueryRow(selection+" WHERE id=?", id))
}

func (a *App) list() ([]Video, error) {
	rows, err := a.db.Query(selection + " ORDER BY created DESC, rowid DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Video{}
	for rows.Next() {
		v, e := readVideo(rows)
		if e != nil {
			return nil, e
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (a *App) recoverJobs() error {
	_, err := a.db.Exec("UPDATE videos SET status='queued',stage='pending',position=0 WHERE status='running'")
	return err
}

func (a *App) queue(ctx context.Context) {
	for ctx.Err() == nil {
		v, err := readVideo(a.db.QueryRow(selection + " WHERE status='queued' ORDER BY created,rowid LIMIT 1"))
		if err == nil {
			err = a.process(ctx, v)
		}
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				fmt.Fprintln(os.Stderr, strings.TrimSpace(err.Error()))
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}
