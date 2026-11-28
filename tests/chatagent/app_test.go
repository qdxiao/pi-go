package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qdxiao/pi-go/memory"
)

func fixtures(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/fx/"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"date":"2026-10-30","base":"USD","quote":"CNY","rate":6.6571}`)
		case r.URL.Path == "/search":
			w.Header().Set("Content-Type", "application/rss+xml")
			fmt.Fprint(w, `<rss><channel><item><title>Go 官方</title><link>https://go.dev/</link><description>Go language &amp; docs</description></item></channel></rss>`)
		case r.URL.Path == "/page":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><title>Document</title><script>secret-script</script><body><h1>Public article</h1><p>Hello world</p></body></html>`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s
}
func testApp(t *testing.T, cfg settings) (*app, *httptest.Server, *http.Client) {
	t.Helper()
	fixture := fixtures(t)
	a := newApp(memory.New(), cfg)
	a.makeTools = func(key string) *toolService {
		tools := newTools(key)
		tools.fxURL = fixture.URL + "/fx/"
		tools.searchURL = fixture.URL + "/search"
		return tools
	}
	server := httptest.NewServer(a.handler())
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	t.Cleanup(func() {
		a.mu.Lock()
		for _, r := range a.runs {
			r.cancel()
		}
		a.mu.Unlock()
		a.workers.Wait()
		server.Close()
	})
	request(t, client, server.URL, "/api/config", nil, 200)
	return a, server, client
}
func request(t *testing.T, client *http.Client, base, path string, body any, status int) map[string]any {
	t.Helper()
	var response *http.Response
	var err error
	if body == nil {
		response, err = client.Get(base + path)
	} else {
		raw, _ := json.Marshal(body)
		response, err = client.Post(base+path, "application/json", bytes.NewReader(raw))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s status=%d expected=%d body=%s", path, response.StatusCode, status, raw)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func session(t *testing.T, c *http.Client, url string) string {
	return request(t, c, url, "/api/sessions", map[string]string{"title": "test"}, 201)["id"].(string)
}
func frames(t *testing.T, c *http.Client, url, runID string, after int) []frame {
	t.Helper()
	r, err := c.Get(fmt.Sprintf("%s/api/runs/%s/events?after=%d", url, runID, after))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatal("stream", r.StatusCode)
	}
	scan := bufio.NewScanner(r.Body)
	scan.Buffer(make([]byte, 4096), 1<<20)
	var out []frame
	for scan.Scan() {
		if strings.HasPrefix(scan.Text(), "data: ") {
			var f frame
			if err = json.Unmarshal([]byte(strings.TrimPrefix(scan.Text(), "data: ")), &f); err != nil {
				t.Fatal(err)
			}
			out = append(out, f)
		}
	}
	if err = scan.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
func TestChatTraceHistoryAndScope(t *testing.T) {
	a, server, c := testApp(t, settings{Mode: "demo"})
	sid := session(t, c, server.URL)
	started := request(t, c, server.URL, "/api/chat", map[string]string{"sessionId": sid, "text": "100 美元换成人民币"}, 202)
	runID := started["runId"].(string)
	events := frames(t, c, server.URL, runID, 0)
	start, result, done := -1, -1, -1
	for i, f := range events {
		switch f.Type {
		case "tool_start":
			start = i
		case "tool_result":
			result = i
			raw, _ := json.Marshal(f.Data)
			if !strings.Contains(string(raw), `"converted":"665.71"`) {
				t.Fatal(string(raw))
			}
		case "done":
			done = i
		}
	}
	if !(start >= 0 && result > start && done > result) {
		t.Fatalf("trace order %d/%d/%d", start, result, done)
	}
	tail := frames(t, c, server.URL, runID, events[len(events)-2].ID)
	if len(tail) != 1 || tail[0].Type != "done" {
		t.Fatal("cursor replay", tail)
	}
	history := request(t, c, server.URL, "/api/sessions/"+sid, nil, 200)
	if len(history["messages"].([]any)) != 2 {
		t.Fatal(history)
	}
	jar, _ := cookiejar.New(nil)
	other := &http.Client{Jar: jar}
	request(t, other, server.URL, "/api/config", nil, 200)
	request(t, other, server.URL, "/api/sessions/"+sid, nil, 404)
	// Drop ephemeral run frames to exercise persisted Snapshot reconstruction.
	a.mu.Lock()
	delete(a.runs, runID)
	a.mu.Unlock()
	restored := frames(t, c, server.URL, runID, 0)
	found := false
	for _, f := range restored {
		found = found || f.Type == "tool_result"
	}
	if !found {
		t.Fatal("saved tool result missing")
	}
}
func TestActualDeepSeekAdapterToolLoop(t *testing.T) {
	var calls atomic.Int32
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-test-key" {
			t.Error("missing auth")
		}
		var input map[string]any
		_ = json.NewDecoder(r.Body).Decode(&input)
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"fx-call\",\"type\":\"function\",\"function\":{\"name\":\"convert_currency\",\"arguments\":\"{\\\"amount\\\":\\\"100\\\",\\\"from\\\":\\\"USD\\\",\\\"to\\\":\\\"CNY\\\"}\"}}]}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n")
		} else {
			messages := input["messages"].([]any)
			hasTool := false
			for _, item := range messages {
				m := item.(map[string]any)
				hasTool = hasTool || m["role"] == "tool"
			}
			if !hasTool {
				t.Error("tool result not fed back")
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"100 美元约 665.71 人民币。\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":6}}\n\ndata: [DONE]\n\n")
		}
	}))
	defer model.Close()
	a, server, c := testApp(t, settings{Mode: "deepseek", Model: "test-model", APIKey: "fake-test-key"})
	a.modelBase = model.URL
	a.modelClient = model.Client()
	sid := session(t, c, server.URL)
	runID := request(t, c, server.URL, "/api/chat", map[string]string{"sessionId": sid, "text": "换汇"}, 202)["runId"].(string)
	events := frames(t, c, server.URL, runID, 0)
	raw, _ := json.Marshal(events)
	if calls.Load() != 2 || !strings.Contains(string(raw), "665.71") || strings.Contains(string(raw), "fake-test-key") {
		t.Fatalf("calls=%d trace=%s", calls.Load(), raw)
	}
	if events[len(events)-1].Data.(map[string]any)["status"] != "completed" {
		t.Fatal("not completed")
	}
}
func TestToolsDecimalSearchReadAndSSRF(t *testing.T) {
	s := fixtures(t)
	tools := newTools("")
	tools.fxURL = s.URL + "/fx/"
	tools.searchURL = s.URL + "/search"
	tools.pages = s.Client()
	result, e := tools.convert(context.Background(), "0.10", "USD", "CNY", "")
	if e != nil || result.(map[string]any)["converted"] != "0.67" {
		t.Fatal(result, e)
	}
	if _, e = tools.convert(context.Background(), "NaN", "USD", "CNY", ""); e == nil {
		t.Fatal("accepted invalid amount")
	}
	search, e := tools.search(context.Background(), "Go", 3)
	if e != nil || len(search.(map[string]any)["results"].([]searchResult)) != 1 {
		t.Fatal(search, e)
	}
	text := htmlText(`<p>Visible</p><script>hidden-secret</script>`)
	if strings.Contains(text, "hidden-secret") || !strings.Contains(text, "Visible") {
		t.Fatal(text)
	}
	for _, ip := range []string{"127.0.0.1", "10.1.1.1", "169.254.169.254", "::1", "fc00::1", "0.0.0.0"} {
		if allowedIP(net.ParseIP(ip)) {
			t.Fatal("private allowed", ip)
		}
	}
	for _, url := range []string{"file:///etc/passwd", "http://user:pass@example.com", "http://example.com:8080"} {
		if publicURL(url) == nil {
			t.Fatal(url)
		}
	}
}
func TestConfigKeysAndCSRF(t *testing.T) {
	_, server, c := testApp(t, settings{Mode: "demo"})
	response := request(t, c, server.URL, "/api/config", map[string]any{"mode": "deepseek", "model": "test-model", "apiKey": "fake-secret", "tavilyKey": "fake-tavily"}, 200)
	raw, _ := json.Marshal(response)
	if strings.Contains(string(raw), "fake-") || response["hasAPIKey"] != true {
		t.Fatal(string(raw))
	}
	req, _ := http.NewRequest("POST", server.URL+"/api/config", strings.NewReader(`{"mode":"demo"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, e := c.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("cross site accepted")
	}
	request(t, c, server.URL, "/api/config", map[string]any{"mode": "demo", "clearAPIKey": true, "clearTavilyKey": true}, 200)
}

func TestStopCancelsActiveRun(t *testing.T) {
	a, server, c := testApp(t, settings{Mode: "demo"})
	sid := session(t, c, server.URL)
	runID := request(t, c, server.URL, "/api/chat", map[string]string{"sessionId": sid, "text": "你好"}, 202)["runId"].(string)
	request(t, c, server.URL, "/api/runs/"+runID+"/cancel", map[string]any{}, 200)
	events := frames(t, c, server.URL, runID, 0)
	last := events[len(events)-1]
	if last.Type != "done" || last.Data.(map[string]any)["status"] != "canceled" {
		t.Fatalf("cancel result %+v", last)
	}
	a.workers.Wait()
}
