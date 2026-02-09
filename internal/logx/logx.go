package logx

import (
	"fmt"
	"log"
	"os"
	"time"
)

// Logger 是一个很薄的日志封装。
// 目的：让输出更像“人说话”，并且每行都带时间与节点名，方便你排查问题。
type Logger struct {
	nodeName string
	l        *log.Logger
}

// New 创建一个新的日志对象。
func New(nodeName string) *Logger {
	return &Logger{
		nodeName: nodeName,
		l:        log.New(os.Stdout, "", 0),
	}
}

// Info 打印普通信息日志。
func (lg *Logger) Info(format string, args ...any) {
	lg.printf("INFO", format, args...)
}

// Warn 打印告警日志（发生了不理想但还能继续的事情）。
func (lg *Logger) Warn(format string, args ...any) {
	lg.printf("WARN", format, args...)
}

// Error 打印错误日志（发生了错误，但程序可能还会尝试继续跑）。
func (lg *Logger) Error(format string, args ...any) {
	lg.printf("ERROR", format, args...)
}

func (lg *Logger) printf(level string, format string, args ...any) {
	// 每条日志统一格式：时间 | 级别 | 节点名 | 具体内容
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	msg := fmt.Sprintf(format, args...)
	lg.l.Printf("%s | %s | %s | %s", ts, level, lg.nodeName, msg)
}

