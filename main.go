// main.go — agent-drivers-go 入口：配置加载、日志重定向、pid 写入、启动 HTTP 服务
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

var (
	baseDir   string // 程序目录（config.json / 日志 / pid 均在此）
	authToken string
	logFile   *os.File
)

const maxLogSize = 5 << 20 // driver.log 上限 5MB，超出截断重开防无限增长

func logf(format string, args ...any) {
	line := time.Now().Format("2006-01-02 15:04:05") + " " + fmt.Sprintf(format, args...)
	fmt.Println(line)
	if logFile != nil {
		// 日志轮转：超过上限时重开（截断），避免长期运行无限增长
		if fi, err := logFile.Stat(); err == nil && fi.Size() > maxLogSize {
			logFile.Close()
			logFile, _ = os.OpenFile(filepath.Join(baseDir, "driver.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		}
		logFile.WriteString(line + "\n")
	}
}

func boolStr(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func loadToken() string {
	if t := os.Getenv("AUTH_TOKEN"); t != "" {
		return t
	}
	b, err := os.ReadFile(filepath.Join(baseDir, "config.json"))
	if err == nil {
		var c struct {
			AuthToken string `json:"authToken"`
		}
		if json.Unmarshal(b, &c) == nil && c.AuthToken != "" {
			return c.AuthToken
		}
	}
	return ""
}

func main() {
	// 程序目录：可执行文件所在目录（支持从任意 cwd 启动）
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	baseDir = filepath.Dir(exe)

	// 日志重定向：stdout/stderr → server.out.log / server.err.log（对齐 Node 版，隐藏启动也可捕获）
	if f, err := os.OpenFile(filepath.Join(baseDir, "server.out.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
		os.Stdout = f
	}
	if f, err := os.OpenFile(filepath.Join(baseDir, "server.err.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
		os.Stderr = f
	}
	logFile, _ = os.OpenFile(filepath.Join(baseDir, "driver.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)

	authToken = loadToken()

	// pid
	os.WriteFile(filepath.Join(baseDir, "server.pid"), []byte(strconv.Itoa(os.Getpid())), 0644)

	port := os.Getenv("PORT")
	if port == "" {
		port = "2224"
	}

	logf("agent-drivers-go server listening on %s (auth=%s)", port, boolStr(authToken != ""))
	if err := runServer(":" + port); err != nil {
		logf("server error: %v", err)
		os.Exit(1)
	}
}
