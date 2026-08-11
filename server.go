// server.go — HTTP 路由 + token 认证（对齐 Node 版 server.js）
package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"
)

var (
	// engines 按 agent 名路由：server 只依赖 Engine 接口，可测可替换
	engines = map[string]Engine{
		"claude": newClaudeEngine(defaultCwd()),
		"pi":     newPiEngine(defaultCwd()),
	}
	currentMu sync.Mutex
	current   *currentReq
)

// anyBusy 任一引擎忙碌即视为忙碌
func anyBusy() bool {
	for _, eng := range engines {
		if eng.isBusy() {
			return true
		}
	}
	return false
}

// defaultCwd 返回默认工作目录：env AGENT_CWD 优先，否则进程当前目录（无硬编码路径）
func defaultCwd() string {
	if c := os.Getenv("AGENT_CWD"); c != "" {
		return c
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

type currentReq struct {
	Agent     string `json:"agent"`
	StartedAt int64  `json:"startedAt"`
}

type chatPayload struct {
	Agent    string `json:"agent"`
	Text     string `json:"text"`
	MaxTurns int    `json:"maxTurns"`
	Timeout  int    `json:"timeout"` // ms
	Cwd      string `json:"cwd"`
}

func writeJSON(w http.ResponseWriter, code int, obj any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(obj)
}

func checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if authToken == "" {
		return true // 开发模式
	}
	if r.Header.Get("X-Auth-Token") == authToken {
		return true
	}
	writeJSON(w, 401, map[string]string{"error": "unauthorized"})
	return false
}

func runServer(addr string) error {
	mux := newMux()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second, // 防慢客户端挂连接；WriteTimeout 不设（chat 响应长）
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		// graceful shutdown：杀子进程防孤儿（claude/pi），再关 HTTP
		logf("shutting down, killing child processes...")
		for _, eng := range engines {
			eng.stop()
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutCtx)
		return nil
	}
}

func newMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		currentMu.Lock()
		agent := ""
		if current != nil {
			agent = current.Agent
		}
		currentMu.Unlock()
		writeJSON(w, 200, map[string]any{
			"ok":    true,
			"busy":  anyBusy(),
			"agent": agent,
			"auth":  authToken != "",
		})
	})

	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		currentMu.Lock()
		cur := current
		currentMu.Unlock()
		writeJSON(w, 200, map[string]any{
			"claudeBusy": engines["claude"].isBusy(),
			"piBusy":     engines["pi"].isBusy(),
			"current":    cur,
			"auth":       authToken != "",
			"engine":     map[string]string{"claude": "cli", "pi": "rpc"},
		})
	})

	mux.HandleFunc("POST /abort", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		currentMu.Lock()
		agent := ""
		if current != nil {
			agent = current.Agent
		}
		currentMu.Unlock()
		aborted := false
		if eng, ok := engines[agent]; ok && agent != "" {
			eng.abort()
			aborted = true
		}
		logf("abort agent=%s", agent)
		writeJSON(w, 200, map[string]any{"aborted": aborted, "agent": agent})
	})

	mux.HandleFunc("POST /chat", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		// 请求体 1MB 上限（Node 版没有，防挂补充）
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad body"})
			return
		}
		var p chatPayload
		if err := json.Unmarshal(body, &p); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad json"})
			return
		}
		p.Agent = strings.ToLower(p.Agent)
		if p.Agent != "pi" && p.Agent != "claude" {
			p.Agent = "claude" // 默认 claude
		}
		if strings.TrimSpace(p.Text) == "" {
			writeJSON(w, 400, map[string]string{"error": "missing text"})
			return
		}
		var isBusy bool
		if eng, ok := engines[p.Agent]; ok {
			isBusy = eng.isBusy()
		}
		if isBusy {
			writeJSON(w, 409, map[string]string{"error": "busy"})
			return
		}
		currentMu.Lock()
		current = &currentReq{Agent: p.Agent, StartedAt: time.Now().UnixMilli()}
		currentMu.Unlock()
		defer func() {
			currentMu.Lock()
			current = nil
			currentMu.Unlock()
		}()
		logf("chat agent=%s text=%s", p.Agent, truncate(p.Text, 80))

		eng, _ := engines[p.Agent]
		r2, err := eng.chat(r.Context(), chatRequest{
			Text:     p.Text,
			MaxTurns: p.MaxTurns,
			Timeout:  p.Timeout,
			Cwd:      p.Cwd,
		})
		if err != nil {
			logf("chat error: %v", err)
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		m := map[string]any{"agent": p.Agent, "text": r2.Text, "aborted": r2.Aborted}
		if r2.SessionID != "" {
			m["session_id"] = r2.SessionID
		}
		writeJSON(w, 200, m)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, map[string]string{"error": "not found"})
	})

	return mux
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
