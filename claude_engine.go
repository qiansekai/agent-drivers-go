// claude_engine.go — Claude CLI spawn + stream-json 协议（手写协议层，替代 Node 版官方 SDK）
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultClaudeTimeoutMs = 240000 // 4 分钟超时，自动 abort 防挂起
	defaultMaxTurns        = 60
)

type ClaudeEngine struct {
	cwd string

	mu   sync.Mutex
	busy bool

	cmdMu      sync.Mutex
	cmd        *exec.Cmd
	epoch      int // 每次 chat 递增，abort 记录目标 epoch，解决 cmd 赋值窗口竞态
	abortEpoch int // 最近一次 abort 时的 epoch（-1 无 abort）
	aborted    bool
}

func newClaudeEngine(cwd string) *ClaudeEngine {
	return &ClaudeEngine{cwd: cwd}
}

func (e *ClaudeEngine) isBusy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.busy
}

// killTree 杀进程树：Windows 上 claude 是 cmd.exe 包装 node，须 /T 连子进程一起杀
func killTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F").Run()
	} else {
		cmd.Process.Kill()
	}
}

func (e *ClaudeEngine) abort() {
	e.cmdMu.Lock()
	defer e.cmdMu.Unlock()
	if e.cmd == nil {
		return
	}
	e.abortEpoch = e.epoch
	e.aborted = true
	killTree(e.cmd)
}

// stop 优雅停机：杀掉当前子进程
func (e *ClaudeEngine) stop() {
	e.cmdMu.Lock()
	defer e.cmdMu.Unlock()
	killTree(e.cmd)
	e.cmd = nil
}

// claudeEvent 解析 stream-json 事件行（仅解析关心的字段）
type claudeEvent struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Result    string `json:"result"`
	Message   *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

// chat 发送一条消息；每次 spawn 新 claude 进程（--continue 延续最近会话，对齐 Node SDK continue:true）
// ctx 贯穿：客户端断连/超时/abort 统一走 chatCtx.Done()，kill 进程树后带兜底等待退出
func (e *ClaudeEngine) chat(ctx context.Context, req chatRequest) (chatResult, error) {
	e.mu.Lock()
	if e.busy {
		e.mu.Unlock()
		return chatResult{}, fmt.Errorf("claude engine busy")
	}
	e.busy = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.busy = false
		e.mu.Unlock()
	}()

	timeoutMs := req.Timeout
	if timeoutMs <= 0 {
		timeoutMs = defaultClaudeTimeoutMs
	}
	maxTurns := req.MaxTurns
	if maxTurns <= 0 {
		maxTurns = defaultMaxTurns
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = e.cwd
	}
	chatCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	// Node SDK options → CLI flags：
	// continue:true → --continue；permissionMode:acceptEdits → --permission-mode acceptEdits
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--continue", "--permission-mode", "acceptEdits", "--max-turns", strconv.Itoa(maxTurns),
	}
	cmd := exec.Command("claude", args...)
	cmd.Dir = cwd
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return chatResult{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return chatResult{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return chatResult{}, err
	}

	e.cmdMu.Lock()
	e.epoch++
	myEpoch := e.epoch
	e.abortEpoch = -1
	e.aborted = false
	e.cmd = cmd
	e.cmdMu.Unlock()

	if err := cmd.Start(); err != nil {
		e.cmdMu.Lock()
		e.cmd = nil
		e.cmdMu.Unlock()
		return chatResult{}, err
	}

	// 竞态补杀：abort 可能在 Start 前到达（窗口毫秒级），epoch 匹配则补杀刚启动的进程
	e.cmdMu.Lock()
	if e.abortEpoch == myEpoch && e.aborted {
		killTree(cmd)
	}
	e.cmdMu.Unlock()

	// stderr → 日志（排障用）
	go func() {
		b, _ := io.ReadAll(stderr)
		if len(b) > 0 {
			logf("claude stderr: %s", strings.TrimSpace(string(b)))
		}
	}()

	// 发送 user 消息（--input-format stream-json）
	msg := map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": req.Text},
	}
	b, _ := json.Marshal(msg)
	if _, err := stdin.Write(append(b, '\n')); err != nil {
		killTree(cmd)
		return chatResult{}, err
	}
	// 关键：关闭 stdin 通知 claude 输入结束。stream-json 模式 claude 持续读 stdin，
	// 不关会导致进程等待后续输入永不退出（对齐 echo json | claude 的管道关闭行为）
	stdin.Close()

	// 逐行读 stdout（ReadBytes 无行长上限；bufio.Scanner 默认 64KB 会截断长行）
	lines := make(chan []byte, 128)
	done := make(chan error, 1)
	go func() {
		r := bufio.NewReaderSize(stdout, 256*1024)
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				lines <- line
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()

	var out string
	var sessionID string

	for {
		select {
		case line := <-lines:
			var ev claudeEvent
			if err := json.Unmarshal(line, &ev); err != nil {
				continue
			}
			switch ev.Type {
			case "system":
				if ev.Subtype == "init" {
					sessionID = ev.SessionID
				}
			case "assistant":
				if ev.Message != nil {
					for _, b := range ev.Message.Content {
						if b.Type == "text" {
							out += b.Text
						}
					}
				}
			case "result":
				if sessionID == "" {
					sessionID = ev.SessionID
				}
				if out == "" {
					out = ev.Result
				}
			}
		case <-chatCtx.Done():
			// 超时/客户端断连/abort → kill 进程树，带 5s 兜底（taskkill 失败或进程不响应不永久挂）
			e.abort()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
			return chatResult{Text: strings.TrimSpace(out), SessionID: sessionID, Aborted: true}, nil
		case <-done:
			stdin.Close()
			e.cmdMu.Lock()
			ab := e.aborted
			e.cmd = nil
			e.cmdMu.Unlock()
			return chatResult{Text: strings.TrimSpace(out), SessionID: sessionID, Aborted: ab}, nil
		}
	}
}
