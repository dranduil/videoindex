package main

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestContextBeforeIndexing(t *testing.T) {
	body, err := os.ReadFile("examples/edit-brief.json")
	if err != nil {
		t.Fatal(err)
	}
	brief, err := parseBrief([]string{string(body)})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := (&App{}).videoContext(t.Context(), brief)
	if err != nil || plan.Video != nil || len(plan.Searches) != 0 || !slices.Equal(plan.Suggested, []string{"gestures", "sounds", "speech"}) {
		t.Fatal(plan, err)
	}
	plan, err = (&App{}).videoContext(t.Context(), editingBrief{Targets: []editTarget{{Visual: "a person at a podium"}}})
	if err != nil || !slices.Equal(plan.Suggested, []string{"visual"}) {
		t.Fatal(plan, err)
	}
	plan, err = (&App{}).videoContext(t.Context(), editingBrief{Goal: "Explore a session"})
	if err != nil || len(plan.Suggested) != 6 || len(plan.Guide) != 6 {
		t.Fatal(plan, err)
	}
}

func TestContextWithExistingIndex(t *testing.T) {
	a := testApp(t)
	v, err := a.enqueue(Options{Path: "video.mp4", Tracks: []string{"speech", "gestures"}})
	if err != nil {
		t.Fatal(err)
	}
	p := editingBrief{ID: v.ID, Targets: []editTarget{
		{Filter: Filter{Kind: "speech", Text: "finish"}, After: []Condition{{Filter: Filter{Kind: "gesture", Text: "open palm"}, Within: 1500}}},
		{Visual: "a person wearing green"},
		{Filter: Filter{Kind: "sound", Text: "applause"}},
	}}
	pending, err := a.videoContext(t.Context(), p)
	if err != nil || len(pending.Searches) != 0 || pending.Video.Status != "queued" {
		t.Fatal(pending, err)
	}
	if _, err = a.db.Exec(`UPDATE videos SET status='ready',duration=10000,audio=1`); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec(`INSERT INTO events(video,kind,start,end,label,words)
 VALUES(?,'speech',1000,2500,'Private transcript finish','null'),(?,'gesture',2600,3900,'open palm','null')`, v.ID, v.ID); err != nil {
		t.Fatal(err)
	}
	plan, err := a.videoContext(t.Context(), p)
	if err != nil || len(plan.Searches) != 1 || !slices.Equal(plan.Missing, []string{"sounds", "visual"}) {
		t.Fatal(plan, err)
	}
	body, err := json.Marshal(plan)
	if err != nil || strings.Contains(string(body), "Private transcript") || !strings.Contains(string(body), `"observed_labels":[{"text":"open palm","count":1}]`) {
		t.Fatal(string(body), err)
	}
	hits, err := a.search(t.Context(), plan.Searches[0])
	if err != nil || len(hits) != 1 || len(hits[0].Matches) != 1 {
		t.Fatal(hits, err)
	}
	if _, err = a.db.Exec("UPDATE videos SET audio=0"); err != nil {
		t.Fatal(err)
	}
	plan, err = a.videoContext(t.Context(), p)
	if err != nil || len(plan.Searches) != 0 || !slices.Equal(plan.Missing, []string{"visual"}) {
		t.Fatal(plan, err)
	}
	if a.encoder.cmd != nil {
		t.Fatal("planning launched a model")
	}
}

func TestBriefValidation(t *testing.T) {
	for _, raw := range []string{`{"unsafe":"value"}`, `{}{}`, `null`, strings.Repeat(" ", 65537)} {
		if _, err := parseBrief([]string{raw}); err == nil {
			t.Fatal("accepted a malformed brief")
		}
	}
	a := testApp(t)
	invalid := []editingBrief{
		{Goal: strings.Repeat("x", 1201)}, {Language: "invalid"}, {Targets: make([]editTarget, 9)},
		{Targets: []editTarget{{Filter: Filter{Text: "without a kind"}}}},
		{Targets: []editTarget{{Filter: Filter{Kind: "unknown"}}}},
		{Targets: []editTarget{{Filter: Filter{Kind: "visual", Text: "a green shirt"}}}},
		{Targets: []editTarget{{Visual: "stage", Filter: Filter{Text: "text"}}}},
		{Targets: []editTarget{{Filter: Filter{Kind: "speech"}, After: []Condition{{Filter: Filter{Kind: "sound"}}}}}},
	}
	for _, p := range invalid {
		if _, err := a.videoContext(t.Context(), p); err == nil {
			t.Fatal("accepted invalid brief")
		}
	}
	if _, err := a.videoContext(t.Context(), editingBrief{ID: "unknown"}); !errors.Is(err, errNotFound) {
		t.Fatal(err)
	}
}
