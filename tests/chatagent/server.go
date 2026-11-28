package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/adapters/gormstore"
)

//go:embed web/*
var files embed.FS

type frame struct {
	ID   int       `json:"id"`
	Type string    `json:"type"`
	Time time.Time `json:"time"`
	Data any       `json:"data"`
}
type run struct {
	mu          sync.Mutex
	id, session string
	scope       pi.Scope
	frames      []frame
	changed     chan struct{}
	cancel      context.CancelFunc
	finished    bool
	turn        int
}

func (r *run) nextTurn() int { r.mu.Lock(); defer r.mu.Unlock(); r.turn++; return r.turn }
func (r *run) add(kind string, data any) {
	r.mu.Lock()
	if kind == "delta" && len(r.frames) >= 10000 {
		r.mu.Unlock()
		return
	}
	r.frames = append(r.frames, frame{ID: len(r.frames) + 1, Type: kind, Time: time.Now().UTC(), Data: data})
	close(r.changed)
	r.changed = make(chan struct{})
	r.mu.Unlock()
}
func (r *run) wake() { r.mu.Lock(); close(r.changed); r.changed = make(chan struct{}); r.mu.Unlock() }

type app struct {
	store       pi.SessionStore
	mu          sync.Mutex
	config      settings
	runs        map[string]*run
	active      map[string]string
	slots       chan struct{}
	workers     sync.WaitGroup
	ctx         context.Context
	modelBase   string
	modelClient *http.Client
	makeTools   func(string) *toolService
}

func newApp(store pi.SessionStore, cfg settings) *app {
	return &app{store: store, config: cfg, runs: map[string]*run{}, active: map[string]string{}, slots: make(chan struct{}, 4), ctx: context.Background(), makeTools: newTools}
}
func id() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b[:])
}
func scopeFor(w http.ResponseWriter, r *http.Request) pi.Scope {
	cookie, e := r.Cookie("pi_go_chat_owner")
	owner := ""
	if e == nil && len(cookie.Value) == 32 {
		if _, e = hex.DecodeString(cookie.Value); e == nil {
			owner = cookie.Value
		}
	}
	if owner == "" {
		owner = id()
		http.SetCookie(w, &http.Cookie{Name: "pi_go_chat_owner", Value: owner, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 86400 * 365})
	}
	return pi.Scope{TenantID: "local-chat-test", UserID: owner}
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		fail(w, 400, "请求格式无效或内容过大")
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		fail(w, 400, "只能提交一个 JSON 对象")
		return false
	}
	return true
}
func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/config", a.getConfig)
	mux.HandleFunc("POST /api/config", a.setConfig)
	mux.HandleFunc("GET /api/sessions", a.listSessions)
	mux.HandleFunc("POST /api/sessions", a.createSession)
	mux.HandleFunc("GET /api/sessions/{id}", a.history)
	mux.HandleFunc("POST /api/chat", a.chat)
	mux.HandleFunc("GET /api/runs/{id}/events", a.stream)
	mux.HandleFunc("POST /api/runs/{id}/cancel", a.stop)
	static, _ := fs.Sub(files, "web")
	mux.Handle("GET /", http.FileServer(http.FS(static)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, e := net.SplitHostPort(r.Host)
		if e != nil {
			host = r.Host
		}
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			fail(w, 403, "此测试应用仅供本机访问")
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
				fail(w, 403, "不接受跨站请求")
				return
			}
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				fail(w, 415, "请使用 JSON 请求")
				return
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		mux.ServeHTTP(w, r)
	})
}
func (a *app) getConfig(w http.ResponseWriter, r *http.Request) {
	scopeFor(w, r)
	a.mu.Lock()
	cfg := a.config
	a.mu.Unlock()
	provider := "Bing RSS"
	if cfg.TavilyKey != "" {
		provider = "Tavily"
	}
	writeJSON(w, 200, map[string]any{"mode": cfg.Mode, "model": cfg.Model, "hasAPIKey": cfg.APIKey != "", "hasTavilyKey": cfg.TavilyKey != "", "searchProvider": provider, "version": pi.Version})
}
func (a *app) setConfig(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Mode           string `json:"mode"`
		Model          string `json:"model"`
		APIKey         string `json:"apiKey"`
		TavilyKey      string `json:"tavilyKey"`
		ClearAPIKey    bool   `json:"clearAPIKey"`
		ClearTavilyKey bool   `json:"clearTavilyKey"`
	}
	if !decode(w, r, &input) {
		return
	}
	a.mu.Lock()
	next := a.config
	if input.Mode != "demo" && input.Mode != "deepseek" {
		a.mu.Unlock()
		fail(w, 400, "请选择演示或 DeepSeek")
		return
	}
	next.Mode = input.Mode
	next.Model = strings.TrimSpace(input.Model)
	if input.APIKey != "" {
		next.APIKey = strings.TrimSpace(input.APIKey)
	}
	if input.TavilyKey != "" {
		next.TavilyKey = strings.TrimSpace(input.TavilyKey)
	}
	if input.ClearAPIKey {
		next.APIKey = ""
	}
	if input.ClearTavilyKey {
		next.TavilyKey = ""
	}
	if len(next.APIKey) > 4096 || len(next.TavilyKey) > 4096 || len(next.Model) > 150 {
		a.mu.Unlock()
		fail(w, 400, "配置字段过长")
		return
	}
	if next.Mode == "deepseek" && (next.APIKey == "" || next.Model == "") {
		a.mu.Unlock()
		fail(w, 400, "真实模式需要 API Key 和模型 ID")
		return
	}
	a.config = next
	a.mu.Unlock()
	a.getConfig(w, r)
}
func (a *app) listSessions(w http.ResponseWriter, r *http.Request) {
	scope := scopeFor(w, r)
	admin, ok := a.store.(pi.SessionAdmin)
	if !ok {
		fail(w, 500, "存储不支持会话列表")
		return
	}
	page, e := admin.ListSessions(r.Context(), scope, pi.SessionQuery{Limit: 100})
	if e != nil {
		fail(w, 500, "读取会话失败")
		return
	}
	var list []map[string]any
	for _, s := range page.Sessions {
		list = append(list, map[string]any{"id": s.ID, "title": s.Metadata["title"]})
	}
	writeJSON(w, 200, map[string]any{"sessions": list})
}
func (a *app) createSession(w http.ResponseWriter, r *http.Request) {
	scope := scopeFor(w, r)
	var input struct {
		Title string `json:"title"`
	}
	if !decode(w, r, &input) {
		return
	}
	s := pi.NewSession(scope, id())
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = "新的对话"
	}
	s.Metadata = map[string]string{"title": truncate(title, 40)}
	if e := a.store.CreateSession(r.Context(), s); e != nil {
		fail(w, 500, "创建会话失败")
		return
	}
	writeJSON(w, 201, map[string]string{"id": s.ID, "title": s.Metadata["title"]})
}
func (a *app) history(w http.ResponseWriter, r *http.Request) {
	scope := scopeFor(w, r)
	s, e := a.store.LoadSession(r.Context(), scope, r.PathValue("id"))
	if e != nil {
		fail(w, 404, "会话不存在")
		return
	}
	entries, e := pi.SessionEntries(s, s.Branches[s.ActiveBranch].Head)
	if e != nil {
		fail(w, 500, "历史重建失败")
		return
	}
	var messages []map[string]any
	for _, entry := range entries {
		m := entry.Message
		if m.Role == pi.RoleUser || m.Role == pi.RoleAssistant && len(m.ToolCalls) == 0 {
			messages = append(messages, map[string]any{"role": m.Role, "content": m.Content, "runId": entry.RunID})
		}
	}
	a.mu.Lock()
	active := a.active[pi.StorageKey(scope, s.ID)]
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"id": s.ID, "title": s.Metadata["title"], "messages": messages, "activeRun": active})
}
func (a *app) chat(w http.ResponseWriter, req *http.Request) {
	scope := scopeFor(w, req)
	var input struct {
		SessionID string `json:"sessionId"`
		Text      string `json:"text"`
	}
	if !decode(w, req, &input) {
		return
	}
	input.Text = strings.TrimSpace(input.Text)
	if input.Text == "" || len(input.Text) > 16000 {
		fail(w, 400, "请输入 1–16000 字节的消息")
		return
	}
	s, e := a.store.LoadSession(req.Context(), scope, input.SessionID)
	if e != nil {
		fail(w, 404, "会话不存在")
		return
	}
	if s.Closed {
		fail(w, 409, "会话已关闭")
		return
	}
	key := pi.StorageKey(scope, s.ID)
	a.mu.Lock()
	if a.active[key] != "" || s.Branches[s.ActiveBranch].ActiveRun != "" {
		a.mu.Unlock()
		fail(w, 409, "该会话仍有任务运行，或存在需恢复的检查点")
		return
	}
	cfg := a.config
	if cfg.Mode == "deepseek" && (cfg.APIKey == "" || cfg.Model == "") {
		a.mu.Unlock()
		fail(w, 400, "请先在设置中配置模型")
		return
	}
	if len(a.runs) >= 100 {
		for k, v := range a.runs {
			v.mu.Lock()
			finished := v.finished
			v.mu.Unlock()
			if finished {
				delete(a.runs, k)
				break
			}
		}
		if len(a.runs) >= 100 {
			a.mu.Unlock()
			fail(w, 429, "运行数已达上限")
			return
		}
	}
	ctx, cancel := context.WithTimeout(a.ctx, 3*time.Minute)
	r := &run{id: id(), session: s.ID, scope: scope, changed: make(chan struct{}), cancel: cancel}
	a.runs[r.id] = r
	a.active[key] = r.id
	a.workers.Add(1)
	a.mu.Unlock()
	r.add("queued", map[string]any{"runId": r.id, "sessionId": r.session, "mode": cfg.Mode})
	go func() {
		defer cancel()
		defer func() { a.mu.Lock(); delete(a.active, key); a.mu.Unlock() }()
		a.execute(ctx, r, cfg, input.Text)
	}()
	writeJSON(w, 202, map[string]string{"runId": r.id, "sessionId": r.session})
}
func (a *app) findRun(ctx context.Context, scope pi.Scope, id string) (*run, error) {
	a.mu.Lock()
	r := a.runs[id]
	a.mu.Unlock()
	if r != nil {
		if r.scope != scope {
			return nil, pi.ErrNotFound
		}
		return r, nil
	}
	s, e := a.store.Load(ctx, scope, id)
	if e != nil {
		return nil, e
	}
	r = &run{id: s.ID, session: s.SessionID, scope: scope, changed: make(chan struct{}), finished: true}
	r.add("restored", map[string]any{"message": "由已保存快照重建；时间线展示已提交的调用与结果"})
	for _, m := range s.Messages {
		for _, call := range m.ToolCalls {
			var args any
			_ = json.Unmarshal(call.Arguments, &args)
			r.add("tool_start", map[string]any{"callId": call.ID, "name": call.Name, "arguments": args, "restored": true})
		}
		if m.Role == pi.RoleTool {
			var result any
			if json.Unmarshal([]byte(m.Content), &result) != nil {
				result = m.Content
			}
			r.add("tool_result", map[string]any{"callId": m.ToolCallID, "result": result, "isError": m.IsError, "restored": true})
		}
	}
	for _, event := range s.Journal {
		if event.Type == pi.EventCheckpoint {
			r.add("checkpoint", map[string]any{"revision": event.Revision, "status": event.Status, "restored": true})
		}
	}
	if !s.Status.Terminal() {
		r.add("error", map[string]any{"message": "服务重启后该任务未自动运行，请按 SDK 执行权恢复流程处理检查点"})
	}
	r.add("done", map[string]any{"status": s.Status, "runId": s.ID, "restored": true})
	return r, nil
}
func (a *app) stream(w http.ResponseWriter, req *http.Request) {
	scope := scopeFor(w, req)
	r, e := a.findRun(req.Context(), scope, req.PathValue("id"))
	if e != nil {
		fail(w, 404, "运行不存在")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, "流式响应不可用")
		return
	}
	cursor, _ := strconv.Atoi(req.URL.Query().Get("after"))
	if header := req.Header.Get("Last-Event-ID"); header != "" {
		cursor, _ = strconv.Atoi(header)
	}
	if cursor < 0 {
		cursor = 0
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	ticker := time.NewTicker(12 * time.Second)
	defer ticker.Stop()
	for {
		r.mu.Lock()
		if cursor > len(r.frames) {
			cursor = 0
		}
		batch := append([]frame(nil), r.frames[cursor:]...)
		finished := r.finished
		changed := r.changed
		r.mu.Unlock()
		for _, event := range batch {
			data, e := json.Marshal(event)
			if e != nil {
				return
			}
			if _, e = fmt.Fprintf(w, "id: %d\nevent: trace\ndata: %s\n\n", event.ID, data); e != nil {
				return
			}
			cursor = event.ID
		}
		flusher.Flush()
		if finished {
			return
		}
		select {
		case <-req.Context().Done():
			return
		case <-changed:
		case <-ticker.C:
			if _, e = fmt.Fprint(w, ": heartbeat\n\n"); e != nil {
				return
			}
			flusher.Flush()
		}
	}
}
func (a *app) stop(w http.ResponseWriter, req *http.Request) {
	scope := scopeFor(w, req)
	a.mu.Lock()
	r := a.runs[req.PathValue("id")]
	a.mu.Unlock()
	if r == nil || r.scope != scope {
		fail(w, 404, "运行不存在")
		return
	}
	r.cancel()
	writeJSON(w, 200, map[string]bool{"stopping": true})
}
func main() {
	address := os.Getenv("PI_CHAT_ADDR")
	if address == "" {
		address = "127.0.0.1:8088"
	}
	host, _, e := net.SplitHostPort(address)
	if e != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
		panic("PI_CHAT_ADDR 必须是本机回环地址和端口")
	}
	path := os.Getenv("PI_CHAT_DB")
	if path == "" {
		path = ".data/chat.db"
	}
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		panic(e)
	}
	store, e := gormstore.Open("sqlite", path+"?_busy_timeout=5000&_journal_mode=WAL")
	if e != nil {
		panic(e)
	}
	if e = store.Migrate(context.Background()); e != nil {
		panic(e)
	}
	db, e := store.DB().DB()
	if e != nil {
		panic(e)
	}
	defer db.Close()
	cfg := settings{Mode: "demo", APIKey: os.Getenv("DEEPSEEK_API_KEY"), Model: os.Getenv("DEEPSEEK_MODEL"), TavilyKey: os.Getenv("TAVILY_API_KEY")}
	if cfg.APIKey != "" && cfg.Model != "" {
		cfg.Mode = "deepseek"
	}
	app := newApp(store, cfg)
	app.modelBase = os.Getenv("DEEPSEEK_BASE_URL")
	root, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	app.ctx = root
	server := &http.Server{Addr: address, Handler: app.handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		<-root.Done()
		app.mu.Lock()
		for _, r := range app.runs {
			r.cancel()
		}
		app.mu.Unlock()
		ctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = server.Shutdown(ctx)
	}()
	fmt.Printf("pi-go 聊天测试台：http://%s\n默认模式：%s；密钥仅保留服务端内存，不写前端或数据库。\n", address, cfg.Mode)
	if e = server.ListenAndServe(); e != nil && !errors.Is(e, http.ErrServerClosed) {
		panic(e)
	}
	app.workers.Wait()
}
