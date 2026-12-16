package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"polo-agent/internal/protocol"
)

const (
	shellDefaultTimeout = 120 * time.Second
	shellMaxOutput      = 64 * 1024
)

// ShellHub 是 shell 工具共享的状态：工作区级互斥锁 + 后台任务表。
type ShellHub struct {
	mu      sync.Mutex
	running map[string]*ShellJob
	nextID  int
	// guard 是工作区级互斥锁：一次只有一个 Run 在跑命令（§5.7）。
	guard chan struct{}
	Cwd   string
	Tmp   string
}

// ShellJob 是一个后台任务。
type ShellJob struct {
	ID       string
	Command  string
	Cmd      *exec.Cmd
	cancel   context.CancelFunc
	mu       sync.Mutex
	out      strings.Builder
	done     chan struct{}
	DoneFlag bool
	ExitCode int
	Started  time.Time
}

// NewShellHub 建一个 hub。cwd 固定为工作区根，tmp 用于完整输出落盘。
func NewShellHub(cwd, tmp string) *ShellHub {
	return &ShellHub{
		running: map[string]*ShellJob{},
		guard:   make(chan struct{}, 1),
		Cwd:     cwd,
		Tmp:     tmp,
	}
}

// Lock 申请工作区级互斥（非阻塞，供写租约层调用）。
func (h *ShellHub) TryLock() bool {
	select {
	case h.guard <- struct{}{}:
		return true
	default:
		return false
	}
}

// Unlock 释放互斥。
func (h *ShellHub) Unlock() { <-h.guard }

// ShellExec 在（工作区根）执行命令。
type ShellExec struct{ Hub *ShellHub }

func (t *ShellExec) ID() string { return "builtin.shell.exec" }
func (t *ShellExec) Spec() Spec {
	return Spec{
		Name:             "shell_exec",
		Description:      "在工作区根目录执行 shell 命令（默认超时 120s，输出上限 64KB，完整输出落 .agent/tmp/）。什么时候用：需要跑构建/测试/脚本时；什么时候别用：只是想读文件用 fs_read。一次只能有一个 Run 跑命令（工作区级互斥）。不可逆，始终需要审批。",
		Parameters:       schemaOf(map[string]any{"command": str("要执行的命令"), "timeout_ms": num("超时毫秒，默认 120000")}, "command"),
		RequiresApproval: true, ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassCapability),
	}
}
func (t *ShellExec) Execute(ctx context.Context, call Call) Result {
	command, ok := argStr(call, "command")
	if !ok || strings.TrimSpace(command) == "" {
		return ErrorResult("INVALID_ARGS", "缺少 command 参数", "")
	}
	timeout := shellDefaultTimeout
	if v, ok := argInt(call, "timeout_ms"); ok && v > 0 {
		timeout = time.Duration(v) * time.Millisecond
	}
	if !t.Hub.TryLock() {
		return ErrorResult("WORKSPACE_BUSY", "另一个 Run 正在执行命令（工作区级互斥）", "等它结束再试")
	}
	defer t.Hub.Unlock()

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := shellCommand(cctx, command)
	cmd.Dir = t.Hub.Cwd
	out, err := runWithTreeKill(cctx, cmd)
	text := string(out)
	truncated := false
	path := ""
	if len(text) > shellMaxOutput {
		truncated = true
		path = t.Hub.dumpFull(text, "shell")
		text = text[:shellMaxOutput]
	}
	code := 0
	if err != nil {
		if ctx.Err() != nil {
			return ErrorResult("CANCELLED", "命令被取消", "")
		}
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if cctx.Err() == context.DeadlineExceeded {
			return ErrorResult("TIMEOUT", fmt.Sprintf("命令超时（%s）: %s", timeout, command), "加大 timeout_ms 或拆小步骤")
		} else if ctx.Err() != nil {
			return ErrorResult("CANCELLED", "命令被取消", "")
		} else {
			return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
		}
	}
	payload := map[string]any{
		"exitCode":  code,
		"stdout":    text,
		"truncated": truncated,
	}
	if path != "" {
		payload["fullOutputPath"] = path
	}
	if code != 0 {
		payload["ok"] = false
		b, _ := marshalNoErr(payload)
		return Result{OK: false, Content: string(b)}
	}
	b, _ := marshalNoErr(payload)
	return OKResult(string(b))
}

// dumpFull 把完整输出落 .agent/tmp/ 并返回相对路径。
func (h *ShellHub) dumpFull(text, prefix string) string {
	name := fmt.Sprintf("%s-%d.txt", prefix, time.Now().UnixNano())
	full := h.Tmp + string(os.PathSeparator) + name
	if err := os.WriteFile(full, []byte(text), 0o644); err == nil {
		return ".agent/tmp/" + name
	}
	return ""
}

// shellCommand 构造命令（**不用** CommandContext：Linux/Windows 上都由我们自己杀进程树，
// 否则 CommandContext 会先杀掉 cmd.exe，导致 Wait 先返回、子进程留下还占着目录）。
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command("cmd", "/C", command)
	}
	return exec.Command("sh", "-c", command)
}

// ---- 后台三件套 ----

// ShellExecBackground 起一个后台任务。
type ShellExecBackground struct{ Hub *ShellHub }

func (t *ShellExecBackground) ID() string { return "builtin.shell.exec.background" }
func (t *ShellExecBackground) Spec() Spec {
	return Spec{
		Name:             "shell_exec_background",
		Description:      "启动后台命令并立即返回 jobId。什么时候用：跑长时间的服务/构建时；什么时候别用：短命令用 shell_exec。用 shell_job_output 看输出、shell_job_kill 终止。",
		Parameters:       schemaOf(map[string]any{"command": str("要执行的命令")}, "command"),
		RequiresApproval: true, ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassCapability),
	}
}
func (t *ShellExecBackground) Execute(ctx context.Context, call Call) Result {
	command, ok := argStr(call, "command")
	if !ok || strings.TrimSpace(command) == "" {
		return ErrorResult("INVALID_ARGS", "缺少 command 参数", "")
	}
	h := t.Hub
	h.mu.Lock()
	h.nextID++
	id := fmt.Sprintf("job-%d", h.nextID)
	cctx, cancel := context.WithCancel(context.Background())
	cmd := shellCommand(cctx, command)
	cmd.Dir = h.Cwd
	job := &ShellJob{ID: id, Command: command, Cmd: cmd, cancel: cancel, done: make(chan struct{}), Started: time.Now()}
	h.running[id] = job
	h.mu.Unlock()

	stdout, err := cmd.StdoutPipe()
	stderr, err2 := cmd.StderrPipe()
	if err != nil || err2 != nil {
		cancel()
		return ErrorResult("TOOL_EXECUTION_FAILED", "无法接管道", "")
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return ErrorResult("TOOL_EXECUTION_FAILED", err.Error(), "")
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				job.mu.Lock()
				job.out.Write(buf[:n])
				job.mu.Unlock()
			}
			if err != nil {
				break
			}
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				job.mu.Lock()
				job.out.Write(buf[:n])
				job.mu.Unlock()
			}
			if err != nil {
				break
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		job.mu.Lock()
		job.DoneFlag = true
		if ee, ok := err.(*exec.ExitError); ok {
			job.ExitCode = ee.ExitCode()
		}
		job.mu.Unlock()
		close(job.done)
	}()
	return JSONResult(map[string]any{"jobId": id, "status": "running"})
}

// ShellJobOutput 读后台任务输出。
type ShellJobOutput struct{ Hub *ShellHub }

func (t *ShellJobOutput) ID() string { return "builtin.shell.job.output" }
func (t *ShellJobOutput) Spec() Spec {
	return Spec{
		Name:        "shell_job_output",
		Description: "读取后台任务的最新输出（默认最后 16KB）。什么时候用：查看后台任务进展时；什么时候别用：任务还没启动。",
		Parameters:  schemaOf(map[string]any{"id": str("job id"), "tail_bytes": num("读取尾部字节数，默认 16384")}, "id"),
		ParallelSafe: true, ReadOnly: true, Class: string(protocol.ClassControl),
	}
}
func (t *ShellJobOutput) Execute(ctx context.Context, call Call) Result {
	id, ok := argStr(call, "id")
	if !ok {
		return ErrorResult("INVALID_ARGS", "缺少 id 参数", "")
	}
	tail := 16 * 1024
	if v, ok := argInt(call, "tail_bytes"); ok && v > 0 {
		tail = v
	}
	t.Hub.mu.Lock()
	job := t.Hub.running[id]
	t.Hub.mu.Unlock()
	if job == nil {
		return ErrorResult("JOB_NOT_FOUND", "没有这个 job: "+id, "")
	}
	job.mu.Lock()
	text := job.out.String()
	done := job.DoneFlag
	code := job.ExitCode
	job.mu.Unlock()
	if len(text) > tail {
		text = text[len(text)-tail:]
	}
	return JSONResult(map[string]any{"id": id, "output": text, "done": done, "exitCode": code})
}

// ShellJobKill 杀后台任务。
type ShellJobKill struct{ Hub *ShellHub }

func (t *ShellJobKill) ID() string { return "builtin.shell.job.kill" }
func (t *ShellJobKill) Spec() Spec {
	return Spec{
		Name:        "shell_job_kill",
		Description: "终止一个后台任务（含子进程树）。什么时候用：任务不再需要时；什么时候别用：任务已经结束。",
		Parameters:  schemaOf(map[string]any{"id": str("job id")}, "id"),
		ParallelSafe: false, ReadOnly: false, Class: string(protocol.ClassControl),
	}
}
func (t *ShellJobKill) Execute(ctx context.Context, call Call) Result {
	id, ok := argStr(call, "id")
	if !ok {
		return ErrorResult("INVALID_ARGS", "缺少 id 参数", "")
	}
	t.Hub.mu.Lock()
	job := t.Hub.running[id]
	t.Hub.mu.Unlock()
	if job == nil {
		return ErrorResult("JOB_NOT_FOUND", "没有这个 job: "+id, "")
	}
	job.cancel()
	if job.Cmd.Process != nil {
		if runtime.GOOS == "windows" {
			killTree(job.Cmd.Process.Pid)
		} else {
			_ = job.Cmd.Process.Kill()
		}
	}
	return OKResult("已请求终止 " + id)
}

// KillAll 杀掉所有后台任务（app 退出时调用）。
func (h *ShellHub) KillAll() {
	h.mu.Lock()
	jobs := make([]*ShellJob, 0, len(h.running))
	for _, j := range h.running {
		jobs = append(jobs, j)
	}
	h.mu.Unlock()
	for _, j := range jobs {
		j.cancel()
		if j.Cmd != nil && j.Cmd.Process != nil {
			if runtime.GOOS == "windows" {
				killTree(j.Cmd.Process.Pid)
			} else {
				_ = j.Cmd.Process.Kill()
			}
		}
	}
}

func marshalNoErr(v any) ([]byte, error) {
	return jsonMarshal(v)
}

// runWithTreeKill 跑命令并在 ctx 取消时杀进程树。
// Windows 下 cmd.exe 被杀不会带走子进程（比如 ping），子进程仍持有 stdout 管道，
// 导致 CombinedOutput 一直阻塞。这里显式 taskkill /T。
func runWithTreeKill(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		return buf.Bytes(), err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return buf.Bytes(), err
	case <-ctx.Done():
		if cmd.Process != nil {
			if runtime.GOOS == "windows" {
				killTree(cmd.Process.Pid)
			} else {
				_ = cmd.Process.Kill()
			}
		}
		// 再等一小会儿让 Wait 返回，避免泄漏 goroutine
		select {
		case err := <-done:
			return buf.Bytes(), err
		case <-time.After(2 * time.Second):
			return buf.Bytes(), ctx.Err()
		}
	}
}
