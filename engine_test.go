// engine_test.go — 协议解析层与辅助函数单元测试
package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestClaudeEventParse(t *testing.T) {
	// init 事件解析 session_id
	var init claudeEvent
	json.Unmarshal([]byte(`{"type":"system","subtype":"init","session_id":"s-42"}`), &init)
	if init.Type != "system" || init.Subtype != "init" || init.SessionID != "s-42" {
		t.Errorf("init parse: %+v", init)
	}

	// assistant 文本块累加
	var asst claudeEvent
	json.Unmarshal([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"hello "},{"type":"text","text":"world"}]}}`), &asst)
	if asst.Message == nil || len(asst.Message.Content) != 2 {
		t.Fatalf("assistant content parse failed: %+v", asst.Message)
	}
	if asst.Message.Content[0].Text != "hello " || asst.Message.Content[1].Text != "world" {
		t.Errorf("assistant text blocks = %q %q", asst.Message.Content[0].Text, asst.Message.Content[1].Text)
	}

	// result 兜底文本 + session_id
	var res claudeEvent
	json.Unmarshal([]byte(`{"type":"result","result":"final text","session_id":"s-9"}`), &res)
	if res.Result != "final text" || res.SessionID != "s-9" {
		t.Errorf("result parse: %+v", res)
	}

	// 无关事件（hook 等）不应 panic / 误解析
	var hook claudeEvent
	json.Unmarshal([]byte(`{"type":"system","subtype":"hook_started","hook_id":"x"}`), &hook)
	if hook.SessionID != "" {
		t.Errorf("hook event should not set session_id: %+v", hook)
	}
}

func TestRpcEventHelpers(t *testing.T) {
	var st rpcEvent
	json.Unmarshal([]byte(`{"type":"response","success":true,"data":{"isStreaming":false}}`), &st)
	if st.dataIsStreaming() {
		t.Error("isStreaming should be false")
	}
	json.Unmarshal([]byte(`{"type":"response","success":true,"data":{"isStreaming":true}}`), &st)
	if !st.dataIsStreaming() {
		t.Error("isStreaming should be true")
	}
	// 空/缺失 data 不 panic 且返回 false
	var empty rpcEvent
	if empty.dataIsStreaming() {
		t.Error("empty data isStreaming should be false")
	}

	var txt rpcEvent
	json.Unmarshal([]byte(`{"type":"response","success":true,"data":{"text":"  结果文本  "}}`), &txt)
	if txt.dataText() != "结果文本" {
		t.Errorf("dataText = %q want 结果文本", txt.dataText())
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("abcde", 3); got != "abc..." {
		t.Errorf("truncate = %q", got)
	}
	if got := truncate("abc", 5); got != "abc" {
		t.Errorf("truncate short = %q", got)
	}
}

func TestBoolStr(t *testing.T) {
	if boolStr(true) != "on" || boolStr(false) != "off" {
		t.Error("boolStr wrong")
	}
}

func TestDefaultCwd(t *testing.T) {
	os.Unsetenv("AGENT_CWD")
	wd, _ := os.Getwd()
	if defaultCwd() != wd {
		t.Errorf("default cwd = %q, want process cwd %q", defaultCwd(), wd)
	}
	os.Setenv("AGENT_CWD", "C:/test")
	if defaultCwd() != "C:/test" {
		t.Errorf("env cwd not honored: %q", defaultCwd())
	}
	os.Unsetenv("AGENT_CWD")
}
