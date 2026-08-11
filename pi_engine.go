// pi_engine.go — pi RPC 常驻子进程 + JSONL 协议（对齐 Node 版 pi-engine.js）
// 事件流：response(按 id 匹配) / agent_start / agent_settled / message_update(text_delta) / message_end
// abort：发 abort 命令 + 轮询 get_state.isStreaming；abort 后 pi 不发 agent_settled，须轮询中断
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	defaultPiTimeoutMs = 120000
	procExitType       = "__proc_exit__"
)

// getPiCLI 返回 pi CLI 路径：env PI_CLI 优先；其次 PATH 中的 pi 命令；否则返回空（启动时报错）
func getPiCLI() string {
	if p := os.Getenv("PI_CLI"); p != "" {
		return p
	}
	if p, err := exec.LookPath("pi"); err == nil {
		return p
	}
	return ""
}

type rpcEvent struct {
	Type                  string          `json:"type"`
	ID                    string          `json:"id"`
	Success               *bool           `json:"success"`
	Error                 string          `json:"error"`
	Data                  json.RawMessage `json:"data"`
	AssistantMessageEvent *struct {
		Type  string `json:"type"`
		Delta string `json:"delta"`
	} `json:"assistantMessageEvent"`
	Message *struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

func (ev *rpcEvent) dataIsStreaming() bool {
	var d struct {
		IsStreaming bool `json:"isStreaming"`
	}
	json.Unmarshal(ev.Data, &d)
	return d.IsStreaming
}

func (ev *rpcEvent) dataText() string {
	var d struct {
		Text string `json:"text"`
	}
	json.Unmarshal(ev.Data, &d)
	return strings.TrimSpace(d.Text)
}

type PiEngine struct {
	cwd string

	mu        sync.Mutex // busy + listeners
	busy      bool
	listeners []chan *rpcEvent

	procMu         sync.Mutex
	proc           *exec.Cmd
	stdin          io.WriteCloser
	reqId          int
	pending        map[string]chan *rpcEvent
	abortRequested bool
	abortCancel    context.CancelFunc // 收敛 abort 轮询 goroutine：chat 结束/stop 时取消
	abortGen       int                // abort 代次，防旧轮询 defer 误清新轮询的 cancel
}

// cancelAbortPoll 取消进行中的 abort 轮询 goroutine
func (e *PiEngine) cancelAbortPoll() {
	e.procMu.Lock()
	if e.abortCancel != nil {
		e.abortCancel()
		e.abortCancel = nil
	}
	e.procMu.Unlock()
}

func newPiEngine(cwd string) *PiEngine {
	return &PiEngine{cwd: cwd}
}

func (e *PiEngine) isBusy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.busy
}

func (e *PiEngine) ensureProcLocked() error {
	if e.proc != nil && e.proc.Process != nil {
		return nil
	}
	cli := getPiCLI()
	if cli == "" {
		return errors.New("pi CLI not found: set PI_CLI env or add pi to PATH")
	}
	cmd := exec.Command("node", cli, "--mode", "rpc", "--no-session")
	cmd.Dir = e.cwd
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	e.proc = cmd
	e.stdin = stdin
	e.pending = make(map[string]chan *rpcEvent)
	e.abortRequested = false

	go func() {
		io.Copy(io.Discard, stderr)
	}()
	go e.loop(stdout)
	return nil
}

func (e *PiEngine) loop(stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 256*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			e.handleLine(line)
		}
		if err != nil {
			break
		}
	}
	// 进程退出：reject 所有 pending（send 收到 procExitType 报错）
	e.procMu.Lock()
	for id, ch := range e.pending {
		ch <- &rpcEvent{Type: procExitType}
		delete(e.pending, id)
	}
	e.proc = nil
	e.stdin = nil
	e.procMu.Unlock()
}

func (e *PiEngine) handleLine(line []byte) {
	var ev rpcEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	e.procMu.Lock()
	if ev.Type == "response" && ev.ID != "" {
		if ch, ok := e.pending[ev.ID]; ok {
			delete(e.pending, ev.ID)
			ch <- &ev
			e.procMu.Unlock()
			return
		}
	}
	e.procMu.Unlock()

	e.mu.Lock()
	for _, l := range e.listeners {
		select {
		case l <- &ev:
		default:
		}
	}
	e.mu.Unlock()
}

// send 发送一条 RPC 命令并等待 response
func (e *PiEngine) send(cmd map[string]any) (*rpcEvent, error) {
	e.procMu.Lock()
	if err := e.ensureProcLocked(); err != nil {
		e.procMu.Unlock()
		return nil, err
	}
	e.reqId++
	id := fmt.Sprintf("req_%d", e.reqId)
	full := make(map[string]any, len(cmd)+1)
	for k, v := range cmd {
		full[k] = v
	}
	full["id"] = id
	ch := make(chan *rpcEvent, 1)
	e.pending[id] = ch
	e.procMu.Unlock()

	b, _ := json.Marshal(full)
	b = append(b, '\n')
	if _, err := e.stdin.Write(b); err != nil {
		e.procMu.Lock()
		delete(e.pending, id)
		e.procMu.Unlock()
		return nil, err
	}

	select {
	case ev := <-ch:
		if ev.Type == procExitType {
			return nil, errors.New("pi process exited")
		}
		return ev, nil
	case <-time.After(30 * time.Second):
		e.procMu.Lock()
		delete(e.pending, id)
		e.procMu.Unlock()
		return nil, errors.New("pi send timeout")
	}
}

func (e *PiEngine) stop() {
	e.cancelAbortPoll()
	e.procMu.Lock()
	defer e.procMu.Unlock()
	if e.proc != nil && e.proc.Process != nil {
		e.proc.Process.Kill()
	}
	e.proc = nil
}

func (e *PiEngine) abort() {
	e.procMu.Lock()
	e.abortRequested = true
	// 取消上一轮 abort 轮询（若有），重建一个新的
	if e.abortCancel != nil {
		e.abortCancel()
	}
	gen := e.abortGen + 1
	e.abortGen = gen
	ctx, cancel := context.WithCancel(context.Background())
	e.abortCancel = cancel
	e.procMu.Unlock()

	// 异步：发 abort 命令 + 轮询 get_state.isStreaming（对齐 Node 版，不阻塞 /abort 响应）
	// goroutine 生命周期收敛：chat 结束/stop 时 cancel，最多 10s 兜底
	go func() {
		defer func() {
			e.procMu.Lock()
			if e.abortGen == gen { // 仍是本代 abort 才清，防覆盖新轮询
				e.abortCancel = nil
			}
			e.procMu.Unlock()
		}()
		e.send(map[string]any{"type": "abort"})
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
			st, err := e.send(map[string]any{"type": "get_state"})
			if err == nil && st.Success != nil && *st.Success && !st.dataIsStreaming() {
				return
			}
		}
	}()
}

// chat 发送消息；正常完成靠 agent_settled，abort 用轮询标志中断
// ctx 贯穿：客户端断连/超时走 chatCtx.Done() 快速返回
func (e *PiEngine) chat(ctx context.Context, req chatRequest) (chatResult, error) {
	e.mu.Lock()
	if e.busy {
		e.mu.Unlock()
		return chatResult{}, fmt.Errorf("pi engine busy")
	}
	e.busy = true
	e.mu.Unlock()
	defer func() {
		e.cancelAbortPoll() // 结束前取消 abort 轮询，防 goroutine 残留
		e.mu.Lock()
		e.busy = false
		e.mu.Unlock()
	}()

	// /chat 传不同 cwd：重启子进程切换工作目录（对齐 Node 版）
	cwd := req.Cwd
	if cwd != "" && cwd != e.cwd {
		e.stop()
		e.procMu.Lock()
		e.cwd = cwd
		e.procMu.Unlock()
	}

	e.procMu.Lock()
	e.abortRequested = false
	e.procMu.Unlock()

	timeoutMs := req.Timeout
	if timeoutMs <= 0 {
		timeoutMs = defaultPiTimeoutMs
	}
	chatCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	// 订阅事件
	listener := make(chan *rpcEvent, 128)
	e.mu.Lock()
	e.listeners = append(e.listeners, listener)
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		for i, l := range e.listeners {
			if l == listener {
				e.listeners = append(e.listeners[:i], e.listeners[i+1:]...)
				break
			}
		}
		e.mu.Unlock()
	}()

	var out string
	collect := func(ev *rpcEvent) {
		switch ev.Type {
		case "message_update":
			if ev.AssistantMessageEvent != nil && ev.AssistantMessageEvent.Type == "text_delta" {
				out += ev.AssistantMessageEvent.Delta
			}
		case "message_end":
			if ev.Message != nil && ev.Message.Role == "assistant" {
				t := ""
				for _, b := range ev.Message.Content {
					if b.Type == "text" {
						t += b.Text
					}
				}
				if t != "" {
					out = t // 完整文本覆盖（一次输出时可能没有 text_delta 流）
				}
			}
		}
	}

	pResp, err := e.send(map[string]any{"type": "prompt", "message": req.Text})
	if err != nil {
		return chatResult{}, fmt.Errorf("pi prompt send: %w", err)
	}
	if pResp.Success == nil || !*pResp.Success {
		return chatResult{}, fmt.Errorf("pi prompt rejected: %s", pResp.Error)
	}

	deadline := time.Now().Add(time.Duration(timeoutMs) * time.Millisecond)
	for {
		select {
		case <-chatCtx.Done():
			return chatResult{}, errors.New("pi chat timeout or cancelled")
		case ev := <-listener:
			switch ev.Type {
			case "message_update", "message_end":
				collect(ev)
			case "agent_settled":
				e.procMu.Lock()
				ab2 := e.abortRequested
				e.procMu.Unlock()
				if ab2 {
					return chatResult{Text: strings.TrimSpace(out), Aborted: true}, nil
				}
				// 兜底：取最后一条 assistant 完整文本（一次性输出时）
				if t, err := e.getLastText(); err == nil && t != "" {
					out = t
				}
				return chatResult{Text: strings.TrimSpace(out), Aborted: false}, nil
			}
		case <-time.After(150 * time.Millisecond):
			// pi 协议级 abort：150ms 轮询标志（abort 后 pi 不发 agent_settled）
			e.procMu.Lock()
			ab := e.abortRequested
			e.procMu.Unlock()
			if ab {
				return chatResult{Text: strings.TrimSpace(out), Aborted: true}, nil
			}
			if time.Now().After(deadline) {
				return chatResult{}, errors.New("pi chat timeout")
			}
		}
	}
}

func (e *PiEngine) getLastText() (string, error) {
	resp, err := e.send(map[string]any{"type": "get_last_assistant_text"})
	if err != nil {
		return "", err
	}
	if resp.Success != nil && *resp.Success {
		return resp.dataText(), nil
	}
	return "", nil
}
