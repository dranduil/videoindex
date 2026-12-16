package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestLongTimeline(t *testing.T) {
	a := testApp(t)
	v, err := a.enqueue(Options{Path: "video.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	w := json.NewEncoder(&stream)
	emit := func(m message) {
		if err := w.Encode(m); err != nil {
			t.Fatal(err)
		}
	}
	emit(message{Stage: "probe", Duration: 7200000, Audio: true})
	for i := int64(0); i < 7200000; i += 10000 {
		emit(message{Stage: "video", Position: i})
		if i%30000 == 0 {
			emit(message{Event: Event{Word: Word{Start: i, End: i + 1, Text: "shot change"}, Kind: "scene"}})
		}
		for j := i; j < i+10000; j += 2000 {
			emit(message{Event: Event{Word: Word{Start: j, End: j + 1, Text: "frame"}, Kind: "visual"}, Vector: make([]byte, 3072)})
		}
		if i%70000 == 0 {
			emit(message{Event: Event{Word: Word{Start: i + 3300, End: i + 3900, Text: "open palm"}, Kind: "gesture"}})
		}
	}
	for i := int64(0); i < 7200000; i += 60000 {
		emit(message{Stage: "audio", Position: i})
		for j := i; j < i+60000; j += 5000 {
			emit(message{Event: Event{Word: Word{Start: j, End: j + 3900, Text: "A conversation about information"}, Kind: "speech"}})
		}
	}
	emit(message{Stage: "done", Position: 7200000})
	if err = a.ingest(v.ID, &stream); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("UPDATE videos SET status='ready'"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("INSERT INTO phrases(phrases) VALUES('integrity-check')"); err != nil {
		t.Fatal(err)
	}
	var integrity string
	if err = a.db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatal(integrity, err)
	}
	found, err := a.search(context.Background(), Query{ID: v.ID, Filter: Filter{Text: "conversation"}, From: 7140000})
	if err != nil || len(found) != 12 {
		t.Fatal(len(found), err)
	}
}
