package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var stageID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (u *updater) loadRollbackError() {
	if u.app.cfg.handoffTarget != "" || u.app.cfg.handoffFinal {
		return
	}
	if msg, err := os.ReadFile(filepath.Join(u.app.root, ".update-error")); err == nil {
		u.mu.Lock()
		u.failed = true
		u.state.Phase, u.state.Error = "failed", string(msg)
		u.mu.Unlock()
	}
}

func (u *updater) initialize() {
	root := u.app.root
	if u.app.cfg.handoffTarget != "" {
		if _, _, failed := u.health(); failed {
			u.app.exit()
			return
		}
		go u.completeHandoff()
		return
	}
	if u.app.cfg.handoffFinal {
		go u.finalizeHandoff()
		return
	}
	if msg, err := os.ReadFile(filepath.Join(root, ".update-error")); err == nil {
		u.mu.Lock()
		u.failed = true
		u.state.Phase, u.state.Error = "failed", string(msg)
		u.mu.Unlock()
		os.Remove(filepath.Join(root, ".update-error"))
	}
	_ = withInstallLock(root, func() error {
		cleanupUnusedStages(root)
		return nil
	})
}

func cleanupUnusedStages(root string) {
	entries, _ := os.ReadDir(root)
	pending := pathExists(filepath.Join(root, txFile))
	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		if entry.IsDir() && !pending && (transactionDir(root, dir, ".rollback-") || transactionDir(root, dir, ".stage-")) {
			os.RemoveAll(dir)
			continue
		}
		id, ok := strings.CutPrefix(entry.Name(), ".update-")
		if !ok || !stageID.MatchString(id) || !entry.IsDir() {
			continue
		}
		owner, err := os.ReadFile(filepath.Join(dir, ".owner"))
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(string(owner))
		if err == nil && pid > 0 && !updateProcessAlive(pid) {
			current, err := os.ReadFile(filepath.Join(dir, ".owner"))
			if err == nil && string(current) == string(owner) {
				os.RemoveAll(dir)
			}
		}
	}
}

func writeStageOwner(dir string) error {
	return os.WriteFile(filepath.Join(dir, ".owner"), []byte(strconv.Itoa(os.Getpid())), 0600)
}

const legacyWindowsExecutable = "潮生.exe"

func installedExecutable(dir string) (string, error) {
	names := []string{executableName()}
	if runtime.GOOS == "windows" {
		names = append(names, legacyWindowsExecutable)
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() {
			return path, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("找不到安装目录中的启动器：%w", os.ErrNotExist)
}

func (u *updater) childCommand(exe string, extra ...string) *exec.Cmd {
	cfg := u.app.cfg
	args := []string{"--no-open", "--port", strconv.Itoa(cfg.port)}
	if cfg.dataDir != "" {
		args = append(args, "--data-dir", cfg.dataDir)
	}
	if cfg.headless {
		args = append(args, "--headless")
	}
	if cfg.loopback {
		args = append(args, "--loopback")
	}
	cmd := exec.Command(exe, append(args, extra...)...)
	cmd.Dir = filepath.Dir(exe)
	return cmd
}

func (u *updater) handoff(state updateRecord) {
	nonce := updateID()
	u.app.beginUpdateLeaseGrace(20 * time.Second)
	u.app.closeListener()
	err := u.app.suspendNativeProfiles()
	if err == nil {
		cmd := u.childCommand(filepath.Join(state.stage, executableName()), "--handoff-target", u.app.root, "--handoff-parent", strconv.Itoa(os.Getpid()), "--handoff-nonce", nonce)
		err = cmd.Start()
		if err == nil {
			exited := make(chan struct{})
			go func() { cmd.Wait(); close(exited) }()
			if u.childListening(exited, state.TargetVersion, nonce) {
				u.app.exit()
				return
			}
			cmd.Process.Kill()
			<-exited
			err = errors.New("新版本未能接管本地地址")
		}
	}
	os.RemoveAll(state.stage)
	u.mu.Lock()
	u.state.Phase, u.state.stage, u.state.Error = "failed", "", "新版本启动失败，已恢复旧版本："+err.Error()
	u.mu.Unlock()
	u.app.resumeNativeProfiles()
	if restoreErr := u.app.listen(5 * time.Second); restoreErr != nil {
		u.mu.Lock()
		u.state.Error = "新版本启动失败，旧版本无法重新监听：" + restoreErr.Error()
		u.mu.Unlock()
		log.Print(restoreErr)
	}
}

func (u *updater) childListening(exited <-chan struct{}, target, nonce string) bool {
	deadline := time.NewTimer(15 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer deadline.Stop()
	defer tick.Stop()
	address := "http://127.0.0.1:" + strconv.Itoa(u.app.cfg.port) + "/health"
	for {
		select {
		case <-exited:
			return false
		case <-deadline.C:
			return false
		case <-tick.C:
			if childHealthy(address, target, nonce) {
				return true
			}
		}
	}
}

var updateHealthClient = http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func childHealthy(address, target, nonce string) bool {
	res, err := updateHealthClient.Get(address)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var v struct {
		OK, HandoffFailed     bool
		Version, HandoffNonce string
	}
	return res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(&v) == nil && v.OK && !v.HandoffFailed && v.Version == target && v.HandoffNonce == nonce
}

func (u *updater) completeHandoff() {
	app := u.app
	tx, err := u.installAfterParentPending()
	rollbackOK := true
	if err == nil {
		if relaunchErr := u.relaunchCanonical(); relaunchErr == nil {
			app.exit()
			return
		} else {
			err = relaunchErr
			rollbackErr := withInstallLock(app.root, func() error {
				tx.Phase = "rolling_back"
				if err := persistTransaction(app.root, tx); err != nil {
					return err
				}
				_, err := rollbackCommittedInstall(app.root, tx)
				return err
			})
			if rollbackErr != nil {
				rollbackOK = false
				err = errors.Join(err, fmt.Errorf("回滚失败：%w", rollbackErr))
			}
		}
	} else if pathExists(filepath.Join(app.root, txFile)) {
		rollbackOK = false
		err = fmt.Errorf("恢复旧版本失败，保留更新事务：%w", err)
	}
	log.Print(err)
	if updateProcessAlive(app.cfg.handoffParent) {
		app.exit()
		return
	}
	if rollbackOK {
		if restartErr := u.restartRestoredLauncher(err); restartErr == nil {
			app.exit()
			return
		} else {
			err = errors.Join(err, fmt.Errorf("旧版本文件已恢复，但启动失败：%w", restartErr))
			_ = os.Remove(filepath.Join(app.root, ".update-error"))
		}
	}
	// The stage still has its own executable and web assets. Keep serving them
	// rather than abandoning the user or claiming an incomplete rollback succeeded.
	app.closeListener()
	app.resumeNativeProfiles()
	listenErr := app.listen(5 * time.Second)
	if listenErr != nil {
		err = errors.Join(err, fmt.Errorf("临时程序无法重新监听：%w", listenErr))
	}
	u.mu.Lock()
	u.failed = true
	u.ready = listenErr == nil
	u.state.Phase, u.state.Error = "failed", err.Error()
	u.mu.Unlock()
	log.Print(err)
}

func (u *updater) restartRestoredLauncher(cause error) error {
	app := u.app
	original, err := installedExecutable(app.root)
	if err != nil {
		return err
	}
	// The old executable may predate M0, so use its native version metadata
	// rather than new handoff arguments or a new health-response field.
	target, err := executableVersion(original)
	if err != nil || target == "" {
		// Unstamped Go development builds still expose their actual version.
		ctx, cancel := context.WithTimeout(app.ctx, 2*time.Second)
		defer cancel()
		probe := exec.CommandContext(ctx, original, "--print-version", "--headless", "--no-open")
		probe.Dir = app.root
		out, probeErr := probe.Output()
		var info struct{ Version string }
		if probeErr != nil || json.Unmarshal(out, &info) != nil || info.Version == "" {
			return errors.New("无法确认恢复的旧程序版本")
		}
		target = info.Version
	}
	if err := writeFileSync(filepath.Join(app.root, ".update-error"), []byte("更新安装失败，已恢复旧版本："+cause.Error()), 0600); err != nil {
		return err
	}
	app.beginUpdateLeaseGrace(20 * time.Second)
	app.closeListener()
	if err := app.suspendNativeProfiles(); err != nil {
		return fmt.Errorf("无法释放本地存档锁：%w", err)
	}
	cmd := u.childCommand(original)
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	address := "http://127.0.0.1:" + strconv.Itoa(app.cfg.port) + "/health"
	ctx, cancel := context.WithTimeout(app.ctx, 8*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-exited:
			return errors.New("旧程序提前退出")
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-exited
			return errors.New("旧程序未及时恢复健康服务")
		case <-tick.C:
			if restoredHealthy(ctx, address, target) {
				return nil
			}
		}
	}
}

func restoredHealthy(ctx context.Context, address, target string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	res, err := updateHealthClient.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var h struct {
		OK      bool
		Version string
	}
	return res.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(&h) == nil && h.OK && h.Version == target
}

func (u *updater) relaunchCanonical() error {
	app := u.app
	canonical := filepath.Join(app.root, executableName())
	finalNonce := updateID()
	app.beginUpdateLeaseGrace(20 * time.Second)
	app.closeListener()
	if err := app.suspendNativeProfiles(); err != nil {
		return fmt.Errorf("无法释放本地存档锁：%w", err)
	}
	cmd := u.childCommand(canonical, "--handoff-final", "--handoff-stage-pid", strconv.Itoa(os.Getpid()), "--handoff-nonce", finalNonce)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("无法启动正式路径程序：%w", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	if u.childListening(exited, version, finalNonce) {
		return nil
	}
	_ = cmd.Process.Kill()
	<-exited
	return errors.New("正式路径程序未能接管本地地址")
}

func (u *updater) finalizeHandoff() {
	app := u.app
	// Confirm takeover durably before the stage can observe our handoff nonce
	// and exit. A healthy listener alone is not a committed installation.
	if err := withInstallLock(app.root, func() error {
		tx, err := readTransaction(app.root)
		if err != nil {
			return err
		}
		if tx.Phase != "handoff" || tx.StagePID != app.cfg.handoffStagePID {
			return errors.New("更新事务尚未完成正式交接")
		}
		tx.Phase = "committed"
		return persistTransaction(app.root, tx)
	}); err != nil {
		u.mu.Lock()
		u.failed = true
		u.state.Phase, u.state.Error = "failed", err.Error()
		u.mu.Unlock()
		app.closeListener()
		app.exit()
		log.Print(err)
		return
	}
	u.mu.Lock()
	u.ready = true
	u.mu.Unlock()

	if pid := app.cfg.handoffStagePID; pid > 0 {
		deadline := time.Now().Add(5 * time.Second)
		for updateProcessAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if err := withInstallLock(app.root, func() error {
		tx, err := readTransaction(app.root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if tx.Phase != "committed" || tx.StagePID != app.cfg.handoffStagePID || updateProcessAlive(tx.StagePID) {
				return errors.New("更新事务尚未完成正式交接")
			}
			if err := cleanupTransaction(app.root, tx); err != nil {
				return err
			}
		}
		cleanupUnusedStages(app.root)
		return nil
	}); err != nil {
		log.Print(err)
	}
}

func (u *updater) claimHandoff() error {
	app := u.app
	id, ok := strings.CutPrefix(filepath.Base(app.baseDir), ".update-")
	if !ok || !stageID.MatchString(id) || !sameInstallPath(filepath.Dir(app.baseDir), app.root) || app.cfg.handoffParent <= 0 || app.cfg.handoffNonce == "" {
		return errors.New("更新交接目录或参数无效")
	}
	return writeStageOwner(app.baseDir)
}

func (u *updater) installAfterParentPending() (installTransaction, error) {
	app := u.app
	deadline := time.Now().Add(17 * time.Second)
	for updateProcessAlive(app.cfg.handoffParent) {
		if time.Now().After(deadline) {
			return installTransaction{}, errors.New("旧版启动器未能及时退出")
		}
		time.Sleep(75 * time.Millisecond)
	}
	var tx installTransaction
	err := withInstallLock(app.root, func() error {
		if _, err := recoverTransaction(app.root); err != nil {
			return err
		}
		if pathExists(filepath.Join(app.root, txFile)) {
			return errors.New("其他更新仍在交接中")
		}
		var err error
		tx, err = installUpdatePending(app.baseDir, app.root)
		return err
	})
	return tx, err
}

func sameInstallPath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

const txFile = ".tx-pending.json"

type installTransaction struct {
	RollbackDir string `json:"rollbackDir"`
	StageDir    string `json:"stageDir,omitempty"`
	Phase       string `json:"phase,omitempty"`
	StagePID    int    `json:"stagePID,omitempty"`
	Digest      string `json:"digest,omitempty"`
}

type startupRecovery uint8

const (
	startupContinue startupRecovery = iota
	startupYieldToHandoff
	startupRelaunch
	startupDelegateRecover
)

var errRecoverRunningImage = errors.New("rollback requires replacing the running executable")

func recoverUpdateAtStartup(root string, cfg config) (decision startupRecovery, err error) {
	err = withInstallLock(root, func() error {
		if runtime.GOOS != "windows" {
			decision, err = recoverTransaction(root)
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		// Intercept only the actual replacement of a changed running image.
		// An unchanged old executable can recover in place without delegation.
		decision, err = recoverTransactionWithRename(root, func(from, to string) error {
			if sameInstallPath(exe, to) && (sameInstallPath(to, filepath.Join(root, executableName())) ||
				sameInstallPath(to, filepath.Join(root, legacyWindowsExecutable))) {
				return errRecoverRunningImage
			}
			return renameWithRetry(from, to)
		})
		if !errors.Is(err, errRecoverRunningImage) {
			return err
		}
		tx, err := readTransaction(root)
		if err != nil {
			return err
		}
		if err := delegateStartupRecovery(root, tx, exe, cfg); err != nil {
			return err
		}
		decision = startupDelegateRecover
		return nil
	})
	return decision, err
}

func startupArgs(cfg config) []string {
	args := []string{"--port", strconv.Itoa(cfg.port)}
	if cfg.dataDir != "" {
		args = append(args, "--data-dir", cfg.dataDir)
	}
	if cfg.headless {
		args = append(args, "--headless")
	}
	if cfg.loopback {
		args = append(args, "--loopback")
	}
	if cfg.noOpen {
		args = append(args, "--no-open")
	}
	return args
}

func startRecoveryProcess(root, exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	cmd.Dir = root
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func relaunchInstalled(root string, cfg config) error {
	exe, err := installedExecutable(root)
	if err != nil {
		return err
	}
	return startRecoveryProcess(root, exe, startupArgs(cfg))
}

func recoveryHelperName() string {
	return "recover-" + executableName()
}

func delegateStartupRecovery(root string, tx installTransaction, exe string, cfg config) error {
	helper := filepath.Join(tx.StageDir, recoveryHelperName())
	// Never overwrite the helper in place: a prior interrupted recovery may
	// have left either a partial copy or a helper that is still exiting.
	tmp := filepath.Join(tx.StageDir, "recover-"+updateID()+".tmp")
	defer os.Remove(tmp)
	if err := copyUpdateFile(exe, tmp); err != nil {
		return err
	}
	if err := renameWithRetry(tmp, helper); err != nil {
		return err
	}
	return startRecoveryProcess(root, helper, append(startupArgs(cfg),
		"--handoff-recover", root, "--handoff-parent", strconv.Itoa(os.Getpid())))
}

func runRecoveryHelper(exe string, cfg config) (int, error) {
	root, err := filepath.Abs(cfg.handoffRecover)
	if err != nil {
		return 1, err
	}
	stage := filepath.Dir(exe)
	if cfg.handoffParent <= 0 || !transactionDir(root, stage, ".stage-") ||
		!sameInstallPath(exe, filepath.Join(stage, recoveryHelperName())) ||
		cfg.handoffTarget != "" || cfg.handoffFinal {
		return 1, errors.New("更新恢复交接目录或参数无效")
	}
	deadline := time.Now().Add(10 * time.Second)
	for updateProcessAlive(cfg.handoffParent) {
		if time.Now().After(deadline) {
			return 1, errors.New("等待恢复交接的启动器退出超时")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := withInstallLock(root, func() error {
		tx, err := readTransaction(root)
		if errors.Is(err, os.ErrNotExist) {
			// Another recovery already finished while we waited.
			return nil
		}
		if err != nil {
			return err
		}
		if !sameInstallPath(tx.StageDir, stage) || (tx.Phase != "rolling_back" && tx.Phase != "") {
			return errors.New("更新恢复交接事务无效")
		}
		if _, err := recoverTransaction(root); err != nil {
			return err
		}
		return relaunchInstalled(root, cfg)
	}); err != nil {
		return 1, err
	}
	return 0, nil
}

func transactionDir(root, path, prefix string) bool {
	id, ok := strings.CutPrefix(filepath.Base(path), prefix)
	if !ok || !stageID.MatchString(id) || !sameInstallPath(root, filepath.Dir(path)) {
		return false
	}
	info, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist) || err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func copyUpdateFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func writeFileSync(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func renameWithRetry(oldPath, newPath string) error {
	delays := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 150 * time.Millisecond, 250 * time.Millisecond, 450 * time.Millisecond}
	var err error
	for attempt := 0; attempt <= len(delays); attempt++ {
		if err = os.Rename(oldPath, newPath); err == nil {
			return nil
		}
		if attempt < len(delays) {
			time.Sleep(delays[attempt])
		}
	}
	return err
}

func installUpdatePending(source, root string) (tx installTransaction, err error) {
	id := updateID()
	tx = installTransaction{RollbackDir: filepath.Join(root, ".rollback-"+id), StageDir: filepath.Join(root, ".stage-"+id), Phase: "installing", StagePID: os.Getpid()}
	if err = os.Mkdir(tx.StageDir, 0700); err != nil {
		return tx, err
	}
	journal := filepath.Join(root, txFile)
	defer func() {
		if !pathExists(journal) {
			os.RemoveAll(tx.StageDir)
			os.RemoveAll(tx.RollbackDir)
		}
	}()
	if err = os.Mkdir(tx.RollbackDir, 0700); err != nil {
		return tx, err
	}
	exe := executableName()
	if err = copyUpdateFile(filepath.Join(source, exe), filepath.Join(tx.StageDir, exe)); err != nil {
		return tx, err
	}
	if pathExists(filepath.Join(root, exe)) {
		if err = copyUpdateFile(filepath.Join(root, exe), filepath.Join(tx.RollbackDir, exe)); err != nil {
			return tx, err
		}
	}
	if err = os.CopyFS(filepath.Join(tx.StageDir, "www"), os.DirFS(filepath.Join(source, "www"))); err != nil {
		return tx, err
	}
	legacy := runtime.GOOS == "windows" && pathExists(filepath.Join(root, legacyWindowsExecutable))
	if legacy {
		if err = copyUpdateFile(filepath.Join(source, exe), filepath.Join(tx.StageDir, legacyWindowsExecutable)); err != nil {
			return tx, err
		}
		if err = copyUpdateFile(filepath.Join(root, legacyWindowsExecutable), filepath.Join(tx.RollbackDir, legacyWindowsExecutable)); err != nil {
			return tx, err
		}
	}
	digest, err := computeReleaseDigest(source)
	if err != nil {
		return tx, err
	}
	tx.Digest = hex.EncodeToString(digest[:])
	if err = persistTransaction(root, tx); err != nil {
		return tx, err
	}
	defer func() {
		if err != nil {
			if _, restore := recoverTransaction(root); restore != nil {
				err = errors.Join(err, fmt.Errorf("恢复旧版本失败：%w", restore))
			}
		}
	}()
	if pathExists(filepath.Join(root, "www")) {
		if err = renameWithRetry(filepath.Join(root, "www"), filepath.Join(tx.RollbackDir, "www")); err != nil {
			return tx, err
		}
	}
	if err = renameWithRetry(filepath.Join(tx.StageDir, "www"), filepath.Join(root, "www")); err != nil {
		return tx, err
	}
	if legacy {
		if err = renameWithRetry(filepath.Join(tx.StageDir, legacyWindowsExecutable), filepath.Join(root, legacyWindowsExecutable)); err != nil {
			return tx, err
		}
	}
	if err = renameWithRetry(filepath.Join(tx.StageDir, exe), filepath.Join(root, exe)); err != nil {
		return tx, err
	}
	tx.Phase = "handoff"
	if err = persistTransaction(root, tx); err != nil {
		return tx, err
	}
	return tx, nil
}

func persistTransaction(root string, tx installTransaction) error {
	data, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(tx.StageDir, 0700); err != nil {
		return err
	}
	tmp := filepath.Join(tx.StageDir, "journal")
	if err := writeFileSync(tmp, data, 0600); err != nil {
		return err
	}
	return renameWithRetry(tmp, filepath.Join(root, txFile))
}

func rollbackCommittedInstall(root string, tx installTransaction) (bool, error) {
	return rollbackCommittedInstallWithRename(root, tx, renameWithRetry)
}

func rollbackCommittedInstallWithRename(root string, tx installTransaction, rename func(string, string) error) (replacedExe bool, err error) {
	if err := os.MkdirAll(tx.StageDir, 0700); err != nil {
		return false, err
	}
	// Keep the backup intact until every restore succeeds, including retries
	// after the process is interrupted midway through rolling back.
	for _, name := range []string{"www", executableName(), legacyWindowsExecutable} {
		dst, backup := filepath.Join(root, name), filepath.Join(tx.RollbackDir, name)
		if !pathExists(backup) {
			if name == "www" && !pathExists(filepath.Join(tx.StageDir, "www")) {
				return replacedExe, errors.New("缺少网页回滚备份")
			}
			if name != executableName() || tx.Phase == "" {
				continue
			}
			// A legacy-only Windows install may have gained a canonical
			// executable. Restore it from the old legacy image instead of
			// moving it away and leaving the canonical path missing.
			backup = filepath.Join(tx.RollbackDir, legacyWindowsExecutable)
			if runtime.GOOS != "windows" || !pathExists(backup) {
				return replacedExe, errors.New("缺少程序回滚备份")
			}
			if !pathExists(dst) {
				continue
			}
		}
		if name != "www" {
			// A failed replacement may have left the old executable untouched
			// (notably when Windows refuses to overwrite an open file).
			// Do not replace it with identical backup bytes in that case.
			if info, err := os.Lstat(dst); err == nil && info.Mode().IsRegular() {
				backupInfo, err := os.Stat(backup)
				if err != nil {
					return replacedExe, err
				}
				before, beforeErr := hashFileSHA256(dst)
				original, backupErr := hashFileSHA256(backup)
				if backupErr != nil {
					return replacedExe, backupErr
				}
				if beforeErr == nil && before == original && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 == backupInfo.Mode().Perm()&0111) {
					continue
				}
			}
		}
		restore := filepath.Join(tx.StageDir, "restore-"+name)
		if err := os.RemoveAll(restore); err != nil {
			return replacedExe, err
		}
		if name == "www" {
			if err := os.CopyFS(restore, os.DirFS(backup)); err != nil {
				return replacedExe, err
			}
			if err := os.RemoveAll(dst); err != nil {
				return replacedExe, err
			}
		} else {
			if err := copyUpdateFile(backup, restore); err != nil {
				return replacedExe, err
			}
		}
		if err := rename(restore, dst); err != nil {
			return replacedExe, err
		}
		if name != "www" {
			replacedExe = true
		}
	}
	return replacedExe, cleanupTransaction(root, tx)
}

func cleanupTransaction(root string, tx installTransaction) error {
	journal := filepath.Join(root, txFile)
	if pathExists(journal) {
		if err := os.Remove(journal); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(tx.RollbackDir); err != nil {
		log.Print(err)
	}
	if tx.StageDir != "" {
		if err := os.RemoveAll(tx.StageDir); err != nil {
			log.Print(err)
		}
	}
	return nil
}

func readTransaction(root string) (installTransaction, error) {
	journal := filepath.Join(root, txFile)
	data, err := os.ReadFile(journal)
	var tx installTransaction
	if err != nil {
		return tx, err
	}
	if err = json.Unmarshal(data, &tx); err != nil {
		return tx, err
	}
	if !transactionDir(root, tx.RollbackDir, ".rollback-") {
		return tx, errors.New("更新恢复目录无效")
	}
	if tx.StageDir != "" && !transactionDir(root, tx.StageDir, ".stage-") {
		return tx, errors.New("更新暂存目录无效")
	}
	return tx, nil
}

func handoffActive(tx installTransaction) bool {
	return tx.Phase == "handoff" && tx.StagePID > 0 && updateProcessAlive(tx.StagePID)
}

func installedFilesIntact(root string, tx installTransaction) bool {
	for _, name := range []string{executableName(), "www/index.html"} {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	if tx.Digest != "" {
		digest, err := computeReleaseDigest(root)
		if err != nil || hex.EncodeToString(digest[:]) != tx.Digest {
			return false
		}
	}
	return verifyReleaseSignature(root, releasePubKey) == nil
}

func recoverTransaction(root string) (startupRecovery, error) {
	return recoverTransactionWithRename(root, renameWithRetry)
}

func recoverTransactionWithRename(root string, rename func(string, string) error) (decision startupRecovery, err error) {
	tx, err := readTransaction(root)
	if errors.Is(err, os.ErrNotExist) {
		return startupContinue, nil
	}
	if err != nil {
		return startupContinue, err
	}
	if handoffActive(tx) {
		return startupYieldToHandoff, nil
	}
	if tx.Phase == "committed" {
		return startupContinue, cleanupTransaction(root, tx)
	}
	if tx.StageDir == "" {
		// A C# launcher may have left its move-based journal here.
		if tx.Phase != "" {
			return startupContinue, errors.New("更新事务缺少暂存目录")
		}
		for _, name := range []string{executableName(), "www", legacyWindowsExecutable} {
			dst, backup := filepath.Join(root, name), filepath.Join(tx.RollbackDir, name)
			if pathExists(backup) && !pathExists(dst) {
				if err = os.Rename(backup, dst); err != nil {
					return decision, err
				}
				if name != "www" {
					decision = startupRelaunch
				}
			}
		}
		return decision, cleanupTransaction(root, tx)
	}
	switch tx.Phase {
	case "": // Older Go journals marked completion by the last executable rename.
		if !pathExists(filepath.Join(tx.StageDir, executableName())) && installedFilesIntact(root, tx) {
			return startupContinue, cleanupTransaction(root, tx)
		}
		// Preserve the legacy format across retries: these journals never
		// backed up the canonical executable.
	case "installing", "handoff", "rolling_back":
		tx.Phase = "rolling_back"
		if err := persistTransaction(root, tx); err != nil {
			return startupContinue, err
		}
	default:
		return startupContinue, errors.New("未知更新事务状态")
	}
	replacedExe, err := rollbackCommittedInstallWithRename(root, tx, rename)
	if replacedExe {
		decision = startupRelaunch
	}
	return decision, err
}
