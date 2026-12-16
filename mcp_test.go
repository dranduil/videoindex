package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type authTransport struct {
	token string
	base  http.RoundTripper
}

func (a authTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	outgoing := request.Clone(request.Context())
	outgoing.Header.Set("Authorization", "Bearer "+a.token)
	return a.base.RoundTrip(outgoing)
}

func TestMCPOverHTTP(t *testing.T) {
	a := testApp(t)
	t.Setenv("VINDEX_MCP_READ_ONLY", "0")
	server := httptest.NewServer(a.handler("local-test"))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	httpClient := server.Client()
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := httpClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatal(response.StatusCode)
	}
	httpClient.Transport = authTransport{"local-test", httpClient.Transport}
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: httpClient}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 8 {
		t.Fatal(list, err)
	}
	call := func(name string, params map[string]any, success bool) []byte {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: params})
		if err != nil || result.IsError == success {
			if result != nil {
				t.Log(result.Content)
			}
			t.Fatal(name, err)
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	call("index_video", map[string]any{"path": "../forbidden.mp4"}, false)
	var v Video
	if err = json.Unmarshal(call("index_video", map[string]any{"path": "video.mp4"}, true), &v); err != nil {
		t.Fatal(err)
	}
	if v.Status != "queued" || len(v.Tracks) != 6 || v.ID == "" {
		t.Fatal(v)
	}
	call("search_video", map[string]any{"video_id": v.ID}, false)
	if _, err = a.db.Exec("UPDATE videos SET status='ready', duration=60000"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec(`INSERT INTO events(video,kind,start,end,label,words) VALUES(?, 'speech',300,5000,'Hello world','[{"text":"Hello","start_ms":300,"end_ms":900},{"text":"world","start_ms":900,"end_ms":1300}]'),(?, 'gesture',1000,1600,'thumb up','null')`, v.ID, v.ID); err != nil {
		t.Fatal(err)
	}
	var state videoDetails
	if err = json.Unmarshal(call("video_status", map[string]any{"video_id": v.ID}, true), &state); err != nil {
		t.Fatal(err)
	}
	if state.Counts["speech"] != 1 || state.Events != 2 {
		t.Fatal(state)
	}
	q := map[string]any{
		"video_id": v.ID, "text": "hello",
		"after": []map[string]any{{"kind": "gesture", "text": "thumb up", "within_ms": 100}},
	}
	var result searchResults
	if err = json.Unmarshal(call("search_video", q, true), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != 1 || len(result.Hits[0].Words) != 0 || len(result.Hits[0].Matches) != 1 || result.Hits[0].End != 900 {
		t.Fatal(result)
	}
	q["include_words"] = true
	if err = json.Unmarshal(call("search_video", q, true), &result); err != nil || len(result.Hits[0].Words) != 1 {
		t.Fatal(err, result)
	}
	q["min_duration_ms"] = 601
	if err = json.Unmarshal(call("search_video", q, true), &result); err != nil || len(result.Hits) != 0 {
		t.Fatal("expected short phrase to be filtered", result, err)
	}
	delete(q, "min_duration_ms")
	q["limit"] = 26
	call("search_video", q, false)
	call("preview_frame", map[string]any{"video_id": v.ID, "at_ms": 60000}, false)
	call("preview_audio", map[string]any{"video_id": v.ID, "start_ms": 0, "end_ms": 20000}, false)
	call("export_clip", map[string]any{"video_id": v.ID, "start_ms": 0, "end_ms": 60001}, false)
}

func TestMCPReadOnly(t *testing.T) {
	a := testApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	clientConn, serverConn := mcp.NewInMemoryTransports()
	serverSession, err := a.mcpServer(true).Connect(ctx, serverConn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "read-only-test", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, clientConn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		if !tool.Annotations.ReadOnlyHint {
			t.Fatal(tool.Name)
		}
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"list_videos", "preview_audio", "preview_frame", "search_video", "video_context", "video_status"}) {
		t.Fatal(names)
	}
}

func TestMCPLock(t *testing.T) {
	a := testApp(t)
	v, err := a.enqueue(Options{Path: "video.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	lock, err := a.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err = a.db.Exec("UPDATE videos SET status='running'"); err != nil {
		t.Fatal(err)
	}
	if err = a.tryJob(t.Context()); err != nil {
		t.Fatal(err)
	}
	v, err = a.video(v.ID)
	if err != nil || v.Status != "running" {
		t.Fatal(v, err)
	}
}
