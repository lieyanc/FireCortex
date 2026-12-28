package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/lieyanc/FireCortex/backend/internal/app"
	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/shared/buildinfo"
)

// 启动形态：
//
//	firecortex                        普通服务器，读 ./config.json（或 --config 指定路径）
//	firecortex --local --data-dir D   桌面 sidecar：SQLite + 本地存储，全部落在 D；
//	                                  监听 127.0.0.1 随机端口，绑定成功后向 stdout 写一行
//	                                  握手 JSON（见 Handoff），父进程据此得知端口与一次性登录授权凭证。
//
// 握手只写一行、只写一次，之后 stdout 不再有任何输出（日志走 stderr），
// 父进程可以按行读取后放心地丢弃 stdout。

// Handoff 是本地模式向父进程输出的握手信息。
type Handoff struct {
	Type    string `json:"type"`
	Version string `json:"version"`
	Origin  string `json:"origin"`
	Grant   string `json:"grant"`
	PID     int    `json:"pid"`
}

// Run 解析命令行并启动服务。
func Run() error {
	return run(os.Args[1:], os.Stdout)
}

func run(args []string, handoffOut io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "install-service":
			return runInstallService(args[1:], handoffOut)
		case "uninstall-service":
			return runUninstallService(args[1:], handoffOut)
		}
	}

	fs := flag.NewFlagSet("firecortex", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configFile := fs.String("config", "", "path to config.json (default: ./config.json)")
	local := fs.Bool("local", false, "run as a desktop sidecar: SQLite + local storage, loopback only")
	dataDir := fs.String("data-dir", "", "data directory for --local (required with --local)")
	skipSetup := fs.Bool("skip-setup", false, "skip first-run Setup Mode and load config directly")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if !*local {
		if *dataDir != "" {
			return errors.New("--data-dir requires --local")
		}
		if !*skipSetup {
			needsSetup, cfgPath, err := config.NeedsSetup(*configFile)
			if err != nil {
				return err
			}
			if needsSetup {
				setupCfg, err := config.LoadForSetup(cfgPath)
				if err != nil {
					return err
				}
				return app.RunSetupMode(setupCfg, cfgPath)
			}
		}
		return app.RunServer(app.Options{ConfigFile: *configFile})
	}

	if *configFile != "" {
		return errors.New("--config cannot be combined with --local")
	}

	absDataDir, err := filepath.Abs(*dataDir)
	if *dataDir == "" || err != nil {
		return errors.New("--local requires --data-dir <absolute path>")
	}

	instance, err := app.NewAppWithOptions(app.Options{LocalDataDir: absDataDir})
	if err != nil {
		return err
	}
	defer instance.Close()

	listener, err := instance.Listen()
	if err != nil {
		return err
	}
	grant, err := instance.IssueLocalGrant()
	if err != nil {
		return err
	}
	handoff := Handoff{
		Type:    "ready",
		Version: buildinfo.ResolveVersion(),
		Origin:  "http://" + listener.Addr().String(),
		Grant:   grant,
		PID:     os.Getpid(),
	}
	line, err := json.Marshal(handoff)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(handoffOut, "%s\n", line); err != nil {
		return fmt.Errorf("write handoff: %w", err)
	}

	// 父进程退出时关闭：壳进程持有本进程 stdin 管道，EOF 即表示其已退出——包括父进程被 SIGKILL、来不及发信号的情况。
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		instance.RequestShutdown()
	}()

	return instance.Serve(listener)
}
