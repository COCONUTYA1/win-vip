//go:build windows
// +build windows

package proc

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// AnyRunning 检查：names 里的进程是否“至少有一个”正在运行。
// 说明：
// - names 建议填 exe 名称，比如 nginx.exe、myapp.exe
// - 为了兼容性，这里用 tasklist（Win10/Win11 都有），不依赖 PowerShell 模块
func AnyRunning(names []string) (bool, string, error) {
	for _, n := range names {
		name := normalizeExeName(n)
		if name == "" {
			continue
		}

		running, out, err := isRunningByTasklist(name)
		if err != nil {
			return false, out, err
		}
		if running {
			return true, out, nil
		}
	}
	return false, "no matching process", nil
}

func isRunningByTasklist(imageName string) (bool, string, error) {
	// /FO CSV /NH：输出统一且好解析（不会受语言影响太多）
	// 示例：
	// tasklist /FI "IMAGENAME eq notepad.exe" /FO CSV /NH
	// => "notepad.exe","1234","Console","1","10,000 K"
	filter := fmt.Sprintf("IMAGENAME eq %s", imageName)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "tasklist", "/FI", filter, "/FO", "CSV", "/NH")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	err := cmd.Run()
	out := buf.String()
	if ctx.Err() != nil {
		return false, out, fmt.Errorf("tasklist 超时（image=%s）", imageName)
	}
	if err != nil {
		return false, out, fmt.Errorf("tasklist 执行失败（image=%s）: %w", imageName, err)
	}

	// tasklist 在“找不到”时通常会输出一行提示，但不会包含 imageName。
	// 我们不能用“字符串包含”判断（不同语言/提示文本可能导致误判）。
	// 更稳的规则：
	// - 如果匹配到进程，输出会是 CSV 行，并且每一行都以双引号开头（例如："notepad.exe",...）
	// - 如果没匹配到，通常是 INFO 提示行，不会以双引号开头
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "\"") {
			// 取第一个 CSV 字段（进程名）进行严格比对
			// 例："notepad.exe","1234",...
			end := strings.Index(line[1:], "\"")
			if end < 0 {
				// 不符合预期格式，当作“没找到”
				return false, out, nil
			}
			got := line[1 : 1+end]
			return strings.EqualFold(got, imageName), out, nil
		}
		// 第一条非空行如果不是 CSV，就认为没匹配到
		return false, out, nil
	}
	return false, out, nil
}

func normalizeExeName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// 用户可能填 nginx / nginx.exe，统一成 *.exe（不强制大小写）
	if !strings.HasSuffix(strings.ToLower(s), ".exe") {
		s += ".exe"
	}
	return s
}

