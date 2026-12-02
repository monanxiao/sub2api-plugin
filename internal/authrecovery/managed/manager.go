package managed

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"iqguard/internal/authrecovery/config"
	"iqguard/internal/authrecovery/recovery"
)

type Manager struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	done       chan error
	digest     string
	url, token string
	root, data string
	status     string
	statusMu   sync.Mutex
}

func New() *Manager { return &Manager{status: "尚未启动"} }
func PackageRoot() (string, error) {
	exe, e := os.Executable()
	if e != nil {
		return "", e
	}
	return filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "..")), nil
}
func (m *Manager) Close() { m.mu.Lock(); defer m.mu.Unlock(); m.stop() }
func (m *Manager) stop() {
	if m.cmd != nil {
		killProcess(m.cmd)
		select {
		case <-m.done:
		case <-time.After(3 * time.Second):
		}
		m.cmd = nil
	}
	m.url = ""
	m.digest = ""
	m.setStatus("已停止")
}
func (m *Manager) setStatus(s string) { m.statusMu.Lock(); m.status = s; m.statusMu.Unlock() }
func (m *Manager) Status() string     { m.statusMu.Lock(); defer m.statusMu.Unlock(); return m.status }
func (m *Manager) Prepare(ctx context.Context, c config.Config) (config.Config, error) {
	return m.prepare(ctx, c, false)
}

// PrepareManual starts the worker without running its scheduled provisioning.
func (m *Manager) PrepareManual(ctx context.Context, c config.Config) (config.Config, error) {
	return m.prepare(ctx, c, true)
}

func workerStateDir(data string, c config.Config) string {
	return filepath.Join(data, "jobs-by-connection-v1", recovery.ConnectionFingerprint(c))
}

func (m *Manager) prepare(ctx context.Context, c config.Config, manual bool) (config.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return c, err
	}
	if !c.ManagedRuntime {
		return c, nil
	}
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	digest := fmt.Sprintf("%t:%x", manual, sum)
	if m.cmd != nil && m.digest == digest {
		select {
		case <-m.done:
			m.cmd = nil
		default:
			c.LoginWorkerURL = m.url
			c.LoginWorkerToken = m.token
			return c, nil
		}
	}
	m.stop()
	m.setStatus("正在初始化内置登录环境")
	root := m.root
	if root == "" {
		var err error
		root, err = PackageRoot()
		if err != nil {
			return c, err
		}
	}
	if _, err := os.Stat(filepath.Join(root, "assets", "worker.tar.gz")); err != nil {
		return c, errors.New("安装包缺少内置登录程序，请安装完整一体插件包")
	}
	data := m.data
	if data == "" && runtime.GOOS == "windows" && os.Getenv("AUTHRECOVERY_TEST_NODE") != "" {
		data = os.Getenv("AUTHRECOVERY_TEST_DATA")
	}
	if data == "" {
		parent := filepath.Dir(filepath.Dir(root))
		if filepath.Base(parent) == "installed" {
			data = filepath.Join(filepath.Dir(parent), "runtime-data", "local.iq-guard")
		} else {
			data = filepath.Join(root, ".managed")
		}
	}
	if err := os.MkdirAll(data, 0700); err != nil {
		return c, errors.New("无法创建插件私有运行目录")
	}
	assets := filepath.Join(data, "assets-optional-proxy-v1")
	if _, err := os.Stat(filepath.Join(assets, "managed.cjs")); err != nil {
		stage, er := os.MkdirTemp(data, ".assets-")
		if er != nil {
			return c, er
		}
		defer os.RemoveAll(stage)
		if er = extract(filepath.Join(root, "assets", "worker.tar.gz"), stage); er != nil {
			return c, errors.New("无法解包内置登录程序")
		}
		if er = os.Rename(stage, assets); er != nil {
			return c, errors.New("无法保存内置登录程序")
		}
	}
	var command string
	var args []string
	env := append(os.Environ(), "HOME="+data, "TMPDIR="+data)
	if runtime.GOOS == "linux" {
		bundle := filepath.Join(root, "assets", "runtime-"+runtime.GOARCH+".tar.gz")
		rt := filepath.Join(data, "runtime-"+runtime.GOARCH+"-0.3.0")
		if _, err := os.Stat(filepath.Join(rt, ".ready")); err != nil {
			stage, er := os.MkdirTemp(data, ".runtime-")
			if er != nil {
				return c, er
			}
			defer os.RemoveAll(stage)
			if _, er = os.Stat(bundle); er == nil {
				er = extract(bundle, stage)
			} else {
				er = bootstrap(ctx, filepath.Join(root, "assets", "runtime-"+runtime.GOARCH+".json"), stage, filepath.Join(data, "download-cache"), m.setStatus)
			}
			if er != nil {
				return c, fmt.Errorf("内置浏览器初始化失败：%w", er)
			}
			if er = os.WriteFile(filepath.Join(stage, ".ready"), []byte("ok"), 0600); er != nil {
				return c, er
			}
			if er = os.Rename(stage, rt); er != nil {
				return c, errors.New("内置浏览器运行环境初始化失败")
			}
		}
		loader := filepath.Join(rt, "lib", "ld-musl-x86_64.so.1")
		if runtime.GOARCH == "arm64" {
			loader = filepath.Join(rt, "lib", "ld-musl-aarch64.so.1")
		}
		libs := filepath.Join(rt, "lib") + ":" + filepath.Join(rt, "usr", "lib")
		command = loader
		args = []string{"--library-path", libs, filepath.Join(rt, "usr", "bin", "node"), filepath.Join(assets, "managed.cjs")}
		env = append(env, "LD_LIBRARY_PATH="+libs, "MANAGED_CHROMIUM_ROOT="+rt, "MANAGED_CHROMIUM_LOADER="+loader, "MANAGED_CHROMIUM_LIBS="+libs, "SSL_CERT_FILE="+filepath.Join(rt, "etc", "ssl", "certs", "ca-certificates.crt"), "NODE_EXTRA_CA_CERTS="+filepath.Join(rt, "etc", "ssl", "certs", "ca-certificates.crt"))
	} else {
		// Windows development fixtures can exercise the exact supervisor lifecycle.
		command = os.Getenv("AUTHRECOVERY_TEST_NODE")
		if command == "" {
			return c, errors.New("此一体插件包仅包含 Linux 浏览器运行环境")
		}
		args = []string{filepath.Join(assets, "managed.cjs")}
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return c, err
	}
	m.token = hex.EncodeToString(token[:])
	payload := map[string]any{"listen_host": "127.0.0.1", "listen_port": 0, "worker_token": m.token, "admin_base_url": c.AdminBaseURL, "admin_api_key": c.AdminAPIKey, "headless": true, "timeout_seconds": c.LoginTimeoutSeconds, "cooldown_minutes": c.CooldownMinutes, "state_dir": workerStateDir(data, c), "accounts": []any{}, "imported_accounts": c.LoginAccounts, "manual_only": manual}
	cmd := exec.Command(command, args...)
	cmd.Dir = assets
	cmd.Env = env
	configureProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return c, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return c, err
	}
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		return c, errors.New("内置登录进程启动失败；请检查平台兼容性")
	}
	m.cmd = cmd
	m.done = make(chan error, 1)
	done := m.done
	go func() { done <- cmd.Wait() }()
	go func() { _ = json.NewEncoder(stdin).Encode(payload); _ = stdin.Close() }()
	ready := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(stdout)
		sent := false
		for s.Scan() {
			line := s.Text()
			if strings.HasPrefix(line, "{") {
				if !sent {
					ready <- line
					sent = true
				} else {
					var p struct {
						Progress string `json:"progress"`
					}
					if json.Unmarshal([]byte(line), &p) == nil && p.Progress != "" {
						m.setStatus(p.Progress)
					}
				}
			}
		}
		if !sent {
			ready <- ""
		}
	}()
	initSeconds := 120 + len(c.LoginAccounts)*(c.LoginTimeoutSeconds+25)
	timer := time.NewTimer(time.Duration(initSeconds) * time.Second)
	defer timer.Stop()
	select {
	case line := <-ready:
		var result struct {
			Ready    bool   `json:"ready"`
			Port     int    `json:"port"`
			Error    string `json:"error"`
			Imported int    `json:"imported"`
			Failed   int    `json:"failed"`
			Errors   []struct {
				Line int    `json:"line"`
				Code string `json:"code"`
			} `json:"errors"`
		}
		if json.Unmarshal([]byte(line), &result) != nil || !result.Ready || result.Port < 1 {
			m.stop()
			m.setStatus("内置登录环境启动失败")
			if len(result.Errors) > 0 {
				return c, fmt.Errorf("第 %d 行账号导入或首次授权失败，请检查凭据、代理和宿主管理密钥", result.Errors[0].Line)
			}
			return c, errors.New("内置登录初始化失败；请检查管理密钥、账号导入及运行环境")
		}
		m.url = fmt.Sprintf("http://127.0.0.1:%d", result.Port)
		m.digest = digest
		status := fmt.Sprintf("内置运行中：%d 个账号，%d 个导入失败", result.Imported, result.Failed)
		if len(result.Errors) > 0 {
			status += fmt.Sprintf("（首个失败在第 %d 行）", result.Errors[0].Line)
			if result.Errors[0].Code == "proxy_detection_failed" {
				status += "：代理协议自动识别失败，未发起登录"
			}
		}
		m.setStatus(status)
		c.LoginWorkerURL = m.url
		c.LoginWorkerToken = m.token
		return c, nil
	case <-ctx.Done():
		m.stop()
		return c, ctx.Err()
	case <-timer.C:
		m.stop()
		return c, errors.New("内置登录环境初始化超时")
	}
}
