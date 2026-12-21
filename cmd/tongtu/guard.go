package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
	"tongtu/internal/app"
	"tongtu/internal/config"
	"tongtu/internal/sysproxy"
)

type guardInfo struct {
	PID   int       `json:"pid"`
	Token string    `json:"token"`
	At    time.Time `json:"at"`
}

func guardStatePath() string { return filepath.Join(config.Dir(), "guard.json") }

var stateActive = sysproxy.Active

func guardLogPath() string { return filepath.Join(config.Dir(), "guard.log") }

const guardLogMaxBytes = 1 << 20

func guardLog(format string, args ...any) {
	if err := config.EnsureDir(); err != nil {
		return
	}
	path := guardLogPath()
	if fi, err := os.Stat(path); err == nil && fi.Size() >= guardLogMaxBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}

func readGuardInfo() (guardInfo, error) {
	var gi guardInfo
	data, err := os.ReadFile(guardStatePath())
	if err != nil {
		return gi, err
	}
	if err := json.Unmarshal(data, &gi); err != nil {
		return gi, err
	}
	return gi, nil
}

func foreignLiveSession() (int, bool) {
	gi, err := readGuardInfo()
	if err != nil {
		return 0, false
	}
	return foreignGuardOwner(gi, os.Getpid(), processAlive)
}

func foreignGuardOwner(gi guardInfo, self int, alive func(int) bool) (int, bool) {
	if gi.PID <= 0 || gi.PID == self || !alive(gi.PID) {
		return 0, false
	}
	return gi.PID, true
}

type guardRunner struct {
	mu              sync.Mutex
	token           string
	started         bool
	alive           bool
	pipeWrite       io.Closer
	breakawayFailed bool
}

var guard = &guardRunner{}

func claimGuard() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		buf = []byte(fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()))
	}
	token := hex.EncodeToString(buf)
	guard.mu.Lock()
	guard.token = token
	guard.mu.Unlock()
	if err := config.EnsureDir(); err != nil {
		return token
	}
	recycleStaleGuard()
	gi := guardInfo{PID: os.Getpid(), Token: token, At: time.Now()}
	data, err := json.Marshal(gi)
	if err != nil {
		return token
	}
	_ = writeFileAtomic(guardStatePath(), data, 0o644)
	return token
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".guard-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func recycleStaleGuard() bool {
	gi, err := readGuardInfo()
	if err != nil {
		return false
	}
	if gi.PID == os.Getpid() || processAlive(gi.PID) {
		return false
	}
	if err := os.Remove(guardStatePath()); err != nil {
		return false
	}
	guardLog("回收上一轮陈旧令牌 pid=%d（该进程已退出）", gi.PID)
	return true
}

func guardClaimed() bool {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	return guard.token != ""
}

func shouldClaimGuard(foreignLive bool) bool { return !foreignLive }

func needLateClaim(wantSys, held bool) bool { return wantSys && held && !guardClaimed() }

func releaseGuard() {
	guard.mu.Lock()
	token := guard.token
	if guard.pipeWrite != nil {
		_ = guard.pipeWrite.Close()
		guard.pipeWrite = nil
	}
	guard.mu.Unlock()
	gi, err := readGuardInfo()
	if err != nil {
		return
	}
	if token == "" || gi.PID != os.Getpid() || gi.Token != token {
		return
	}
	if err := os.Remove(guardStatePath()); err == nil {
		guardLog("主进程优雅退出，已回收本轮令牌 pid=%d", os.Getpid())
	}
}

func guardBreakawayFailed() bool {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	return guard.breakawayFailed
}

func (g *guardRunner) markBreakawayFailed() {
	g.mu.Lock()
	g.breakawayFailed = true
	g.mu.Unlock()
}

func startGuard(log *slog.Logger) {
	guard.mu.Lock()
	if guard.token == "" {
		guard.mu.Unlock()
		return
	}
	if guard.started && guard.alive {
		guard.mu.Unlock()
		return
	}
	guard.started = true
	token := guard.token
	guard.alive = true
	guard.mu.Unlock()
	self, err := os.Executable()
	if err != nil {
		guard.markDead()
		if log != nil {
			log.Warn("崩溃防护：找不到自身可执行文件", "err", err)
		}
		return
	}
	spawn := func(breakaway bool) (*exec.Cmd, io.Closer, error) {
		cmd := exec.Command(self, guardSubcommand,
			"--guard-pid", fmt.Sprint(os.Getpid()),
			"--guard-token", token)
		cmd.SysProcAttr = guardSysProcAttr(breakaway)
		r, w := attachGuardPipe(cmd)
		if err := cmd.Start(); err != nil {
			if r != nil {
				_ = r.Close()
			}
			if w != nil {
				_ = w.Close()
			}
			return cmd, nil, err
		}
		if r != nil {
			_ = r.Close()
		}
		return cmd, w, nil
	}
	cmd, pipeW, err := spawn(true)
	if err != nil {
		breakawayErr := err
		cmd, pipeW, err = spawn(false)
		if err == nil {
			guard.markBreakawayFailed()
			guardLog("监护进程无法脱离作业对象（%v），已退回普通启动（崩溃防护受限 in_job=%v）",
				breakawayErr, inJobObject())
			if log != nil {
				log.Warn("崩溃防护受限：当前启动方式下监护进程无法脱离作业对象，"+
					"异常退出（崩溃/强杀）后系统代理要等下次启动才还原",
					"原因", breakawayErr,
					"建议", "从资源管理器双击启动")
			}
		}
	}
	if err != nil {
		guard.markDead()
		if log != nil {
			log.Warn("崩溃防护：拉起监护进程失败（异常退出时将无法自动还原系统代理）", "err", err)
		}
		return
	}
	guard.mu.Lock()
	if guard.pipeWrite != nil {
		_ = guard.pipeWrite.Close()
	}
	guard.pipeWrite = pipeW
	guard.mu.Unlock()
	guardLog("监护进程已启动 pid=%d（主进程 %d）", cmd.Process.Pid, os.Getpid())
	go func() {
		_ = cmd.Wait()
		guard.markDead()
	}()
}

func (g *guardRunner) markDead() {
	g.mu.Lock()
	g.alive = false
	g.mu.Unlock()
}

func guardNeeded(a *app.App) bool {
	if a == nil {
		return false
	}
	return a.SystemProxyActive()
}

func watchGuard(a *app.App, log *slog.Logger, quit <-chan struct{}) {
	t := time.NewTicker(1500 * time.Millisecond)
	defer t.Stop()
	backoff := time.Duration(0)
	var nextTry time.Time
	for {
		if guardNeeded(a) {
			armRunOnce(log)
			if !guardClaimed() {
				claimGuard()
			}
			guard.mu.Lock()
			alive := guard.alive
			guard.mu.Unlock()
			if !alive && (nextTry.IsZero() || !time.Now().Before(nextTry)) {
				startGuard(log)
				guard.mu.Lock()
				alive = guard.alive
				guard.mu.Unlock()
				if alive {
					backoff = 0
					nextTry = time.Time{}
				} else {
					if backoff == 0 {
						backoff = 3 * time.Second
					} else if backoff < time.Minute {
						backoff *= 2
						if backoff > time.Minute {
							backoff = time.Minute
						}
					}
					nextTry = time.Now().Add(backoff)
				}
			}
		} else {
			backoff = 0
			nextTry = time.Time{}
			if shouldDisarmRunOnce() {
				disarmRunOnce(log)
			}
		}
		select {
		case <-quit:
			return
		case <-t.C:
		}
	}
}

func shouldDisarmRunOnce() bool { return !stateActive() }

const guardSubcommand = "__guard"

var (
	flagGuardPID   int
	flagGuardToken string
)

var guardCmd = &cobra.Command{
	Use:    guardSubcommand,
	Short:  "内部命令：等待主进程退出后还原系统代理（崩溃防护）",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		runGuard(flagGuardPID, flagGuardToken)
		return nil
	},
}

func runGuard(pid int, token string) {
	if pid <= 0 || token == "" {
		return
	}
	guardLog("监护进程启动 watch pid=%d", pid)
	if !waitProcessExit(pid) {
		guardLog("无法等待父进程 %d（可能已退出），立即还原", pid)
	} else {
		guardLog("父进程 %d 已退出，检查是否需要还原", pid)
	}
	gi, err := readGuardInfo()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			guardLog("令牌已被主进程回收（优雅退出），无需还原")
			return
		}
		guardLog("读取令牌失败（%v），跳过还原", err)
		return
	}
	if !guardStillOurs(gi, pid, token) {
		guardLog("令牌已更换（新实例已接管：pid=%d），跳过还原", gi.PID)
		return
	}
	guardLog("开始还原系统代理")
	app.RecoverStale(nil)
	finishGuardCleanup()
	guardLog("还原完成")
}

func finishGuardCleanup() {
	if stateActive() {
		guardLog("系统状态仍由存活的持有者掌管，保留断电自愈项与监护令牌")
		return
	}
	if err := runOnceClear(); err != nil {
		guardLog("撤掉断电自愈项失败: %v", err)
	}
	_ = os.Remove(guardStatePath())
}

func guardStillOurs(gi guardInfo, pid int, token string) bool {
	return gi.PID == pid && gi.Token == token
}

func init() {
	guardCmd.Flags().IntVar(&flagGuardPID, "guard-pid", 0, "被监护的进程 PID")
	guardCmd.Flags().StringVar(&flagGuardToken, "guard-token", "", "本轮监护令牌")
	rootCmd.AddCommand(guardCmd)
}
