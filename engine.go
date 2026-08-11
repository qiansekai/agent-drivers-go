// engine.go — 引擎公共接口与类型：server 按接口编程，可测可替换
package main

import "context"

// chatRequest 统一的 chat 请求参数（pi 引擎忽略 MaxTurns）
type chatRequest struct {
	Text     string
	MaxTurns int    // 仅 claude 使用（默认 60）
	Timeout  int    // ms，0=各引擎默认
	Cwd      string // 空=引擎默认工作目录
}

// chatResult 统一的 chat 返回
type chatResult struct {
	Text      string
	Aborted   bool
	SessionID string // 仅 claude 有（--continue 会话延续）
}

// Engine 引擎接口：claude / pi 均实现，server 按接口路由
type Engine interface {
	chat(ctx context.Context, req chatRequest) (chatResult, error)
	isBusy() bool
	abort()
	stop() // 优雅停机：杀掉子进程防孤儿
}

// 编译期断言：两个引擎必须实现 Engine 接口
var (
	_ Engine = (*ClaudeEngine)(nil)
	_ Engine = (*PiEngine)(nil)
)
