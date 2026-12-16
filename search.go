package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

type Filter struct {
	MinConfidence float64 `json:"min_confidence,omitempty" jsonschema:"Minimum stored detection score from 0 to 1. A positive value selects scored events such as gestures or sounds."`
	MinDuration   int64   `json:"min_duration_ms,omitempty" jsonschema:"Minimum duration of the event or aligned phrase in milliseconds."`
	Kind          string  `json:"kind,omitempty" jsonschema:"Event type. Choose speech, scene, gesture, silence, sound or visual."`
	Text          string  `json:"text,omitempty" jsonschema:"Exact phrase within a transcript segment or label, ignoring case and common accents."`
}
type Condition struct {
	Filter
	Within int64 `json:"within_ms" jsonschema:"Maximum delay after the anchor ends in milliseconds. Range 1 to 600000."`
}
type Query struct {
	Filter
	ID     string      `json:"video_id" jsonschema:"ID of a ready video."`
	Visual string      `json:"visual,omitempty" jsonschema:"Description of a visible moment. Ranks frames by similarity. Omit text when using visual."`
	After  []Condition `json:"after,omitempty" jsonschema:"Require every condition to begin after the same anchor, within its own time window."`
	From   int64       `json:"from_ms,omitempty" jsonschema:"Start of the anchor time window in milliseconds."`
	To     int64       `json:"to_ms,omitempty" jsonschema:"Exclusive end of the anchor time window in milliseconds."`
	Limit  int         `json:"limit,omitempty" jsonschema:"Number of hits to return."`
}
type Hit struct {
	Event
	Score     *float64 `json:"similarity,omitempty"`
	Matches   []Event  `json:"matches,omitempty"`
	ClipStart int64    `json:"clip_start_ms"`
	ClipEnd   int64    `json:"clip_end_ms"`
}

func tokens(s string) []string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(s))
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func align(e Event, phrase []string) []Event {
	if len(phrase) == 0 || len(e.Words) == 0 {
		return []Event{e}
	}
	var terms []string
	var indexes []int
	for i, w := range e.Words {
		for _, part := range tokens(w.Text) {
			terms = append(terms, part)
			indexes = append(indexes, i)
		}
	}
	var found []Event
	for i := 0; i+len(phrase) <= len(terms); i++ {
		if !slices.Equal(terms[i:i+len(phrase)], phrase) {
			continue
		}
		match := e
		match.Words = e.Words[indexes[i] : indexes[i+len(phrase)-1]+1]
		match.Start = match.Words[0].Start
		match.End = max(match.Start+1, match.Words[len(match.Words)-1].End)
		found = append(found, match)
	}
	if len(found) == 0 {
		return []Event{e}
	}
	return found
}

func dot(a, b []byte) float64 {
	var result float64
	for i := 0; i < len(a); i += 4 {
		x := math.Float32frombits(binary.LittleEndian.Uint32(a[i:]))
		y := math.Float32frombits(binary.LittleEndian.Uint32(b[i:]))
		result += float64(x * y)
	}
	return result
}

func (f Filter) validate() error {
	if f.Kind != "" && !slices.Contains([]string{"speech", "visual", "scene", "silence", "sound", "gesture"}, f.Kind) {
		return errors.New("invalid event kind")
	}
	if f.MinConfidence < 0 || f.MinConfidence > 1 || f.MinDuration < 0 {
		return errors.New("min_confidence must be between 0 and 1 and min_duration_ms must be nonnegative")
	}
	if f.MinConfidence > 0 && f.Kind != "" && f.Kind != "gesture" && f.Kind != "sound" && f.Kind != "silence" {
		return errors.New("min_confidence requires events with detection scores")
	}
	if f.Kind == "visual" && f.Text != "" {
		return errors.New("use visual instead of text for semantic frame search")
	}
	if len(f.Text) > 1024 {
		return errors.New("text is too long")
	}
	if f.Text != "" && len(tokens(f.Text)) == 0 {
		return errors.New("text requires at least one word")
	}
	return nil
}

func (q *Query) validateFilters() error {
	if q.Visual != "" {
		if q.Text != "" || (q.Kind != "" && q.Kind != "visual") || len(q.Visual) > 1024 || strings.TrimSpace(q.Visual) == "" {
			return errors.New("visual requires a standalone visual phrase")
		}
		q.Kind = "visual"
	}
	if err := q.Filter.validate(); err != nil {
		return err
	}
	if len(q.After) > 5 {
		return errors.New("use at most five after conditions")
	}
	for _, f := range q.After {
		if f.Within < 1 || f.Within > 600000 || (f.Text == "" && f.Kind == "") {
			return errors.New("each after condition needs a filter and within_ms between 1 and 600000")
		}
		if err := f.Filter.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) scan(ctx context.Context, id string, f Filter, from, to int64, visit func(Event, []byte) bool) error {
	phrase := tokens(f.Text)
	sql := `SELECT kind,start,end,label,confidence,words,vector FROM events WHERE video=? AND end>? AND start<?`
	params := []any{id, from, to}
	if f.Kind != "" {
		sql += " AND kind=?"
		params = append(params, f.Kind)
	}
	if f.MinConfidence > 0 {
		sql += " AND confidence>=?"
		params = append(params, f.MinConfidence)
	}
	if f.Text != "" {
		sql += " AND id IN (SELECT docid FROM phrases WHERE phrases MATCH ?)"
		params = append(params, `"`+strings.Join(phrase, " ")+`"`)
	}
	rows, err := a.db.QueryContext(ctx, sql+" ORDER BY start,id", params...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var event Event
		var words string
		var vector []byte
		if err = rows.Scan(&event.Kind, &event.Start, &event.End, &event.Text, &event.Confidence, &words, &vector); err != nil {
			return err
		}
		if words != "null" {
			if err = json.Unmarshal([]byte(words), &event.Words); err != nil {
				return err
			}
		}
		if event.Kind == "visual" && len(vector) != 3072 {
			return errors.New("invalid stored embedding")
		}
		for _, match := range align(event, phrase) {
			if match.End-match.Start >= f.MinDuration && match.End > from && match.Start < to && !visit(match, vector) {
				return nil
			}
		}
	}
	return rows.Err()
}

func (a *App) search(ctx context.Context, q Query) ([]Hit, error) {
	v, err := a.ready(q.ID)
	if err != nil {
		return nil, err
	}
	if q.To == 0 {
		q.To = v.Duration
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.From < 0 || q.To <= q.From || q.Limit < 1 || q.Limit > 200 {
		return nil, errors.New("invalid time window, limit or conditions")
	}
	if err = q.validateFilters(); err != nil {
		return nil, err
	}
	var target []byte
	if q.Visual != "" {
		if !slices.Contains(v.Tracks, "visual") {
			return nil, errors.New("no visual track in this index")
		}
		target, err = a.embed(ctx, q.Visual)
		if err != nil {
			return nil, err
		}
	}
	lists := make([][]Event, len(q.After))
	for i, f := range q.After {
		err = a.scan(ctx, q.ID, f.Filter, q.From, v.Duration, func(e Event, _ []byte) bool {
			lists[i] = append(lists[i], e)
			return true
		})
		if err != nil {
			return nil, err
		}
		sort.SliceStable(lists[i], func(x, y int) bool { return lists[i][x].Start < lists[i][y].Start })
	}
	hits := []Hit{}
	err = a.scan(ctx, q.ID, q.Filter, q.From, q.To, func(e Event, b []byte) bool {
		h := Hit{Event: e, ClipStart: max(0, e.Start-2000)}
		end := e.End
		for i, condition := range q.After {
			list := lists[i]
			j := sort.Search(len(list), func(j int) bool { return list[j].Start >= e.End })
			if j == len(list) || list[j].Start > e.End+condition.Within {
				return true
			}
			h.Matches = append(h.Matches, list[j])
			end = max(end, list[j].End)
		}
		h.ClipEnd = min(v.Duration, end+2000, h.ClipStart+60000)
		if target == nil {
			hits = append(hits, h)
			return len(hits) < q.Limit
		}
		score := dot(target, b)
		h.Score = &score
		at := sort.Search(len(hits), func(i int) bool { return *hits[i].Score < score })
		if at < q.Limit {
			hits = slices.Insert(hits, at, h)
			if len(hits) > q.Limit {
				hits = hits[:q.Limit]
			}
		}
		return true
	})
	return hits, err
}
