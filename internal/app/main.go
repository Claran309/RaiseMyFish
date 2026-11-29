package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	legacyimport "RaiseMyFish/internal/adapters/legacy"
	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
)

// Main 是新 fishd 的唯一命令入口；cmd/fishd 只转调这里。
func Main(args []string, version string) int {
	args, importFlags := stripImportFlags(args)
	command, configPath, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fishd:", err)
		return 2
	}
	if command == "version" {
		fmt.Println(version)
		return 0
	}
	if command == "help" {
		fmt.Println("用法: fishd [-config path] run|migrate|import-legacy [-dry-run] [-report path] [-persona-memory path]|version")
		return 0
	}
	cfg, err := configv2.Load(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fishd:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch command {
	case "migrate":
		if err := runMigrate(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "fishd migrate:", err)
			return 1
		}
		fmt.Println("migrate: ok")
		return 0
	case "run":
		a, err := New(ctx, cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fishd:", err)
			return 1
		}
		shutdownTimeout := time.Duration(cfg.Runtime.ShutdownTimeoutSeconds) * time.Second
		if shutdownTimeout <= 0 {
			shutdownTimeout = 15 * time.Second
		}
		err = a.Run(ctx, cfg.AttentionTick())
		closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		closeErr := a.Close(closeCtx)
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, "fishd:", err)
			return 1
		}
		if closeErr != nil {
			fmt.Fprintln(os.Stderr, "fishd 关闭:", closeErr)
			return 1
		}
		return 0
	case "import-legacy":
		report, err := runLegacyImport(ctx, cfg, importFlags)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fishd import-legacy:", err)
			return 1
		}
		raw, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(raw))
		if importFlags.reportPath != "" {
			if err := os.WriteFile(importFlags.reportPath, raw, 0600); err != nil {
				fmt.Fprintln(os.Stderr, "fishd import-legacy 写报告:", err)
				return 1
			}
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, "fishd: 未知命令", command)
		return 2
	}
}

type legacyImportFlags struct {
	dryRun       bool
	reportPath   string
	personaFiles []string
}

func stripImportFlags(args []string) ([]string, legacyImportFlags) {
	out := make([]string, 0, len(args))
	var flags legacyImportFlags
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-dry-run", "--dry-run":
			flags.dryRun = true
		case "-report", "--report":
			if i+1 < len(args) {
				i++
				flags.reportPath = args[i]
			}
		case "-persona-memory", "--persona-memory":
			if i+1 < len(args) {
				i++
				for _, part := range strings.Split(args[i], ",") {
					if trimmed := strings.TrimSpace(part); trimmed != "" {
						flags.personaFiles = append(flags.personaFiles, trimmed)
					}
				}
			}
		default:
			out = append(out, args[i])
		}
	}
	return out, flags
}

func runLegacyImport(ctx context.Context, cfg configv2.Config, flags legacyImportFlags) (legacyimport.Report, error) {
	dsn, err := cfg.DSN()
	if err != nil {
		return legacyimport.Report{}, err
	}
	timeout := time.Duration(cfg.DB.TimeoutSeconds) * time.Second
	target, err := postgres.Open(ctx, dsn, timeout, postgres.PoolOptions{})
	if err != nil {
		return legacyimport.Report{}, err
	}
	defer target.Close()
	if err := postgres.LegacyImportReady(ctx, target.DB); err != nil {
		return legacyimport.Report{}, err
	}
	legacyEnv := strings.TrimSpace(cfg.Legacy.DSNEnv)
	if legacyEnv == "" {
		return legacyimport.Report{}, errors.New("legacy.dsn_env 不能为空")
	}
	legacyDSN := strings.TrimSpace(os.Getenv(legacyEnv))
	if legacyDSN == "" {
		return legacyimport.Report{}, fmt.Errorf("环境变量 %s 未设置", legacyEnv)
	}
	legacyStore, err := postgres.Open(ctx, legacyDSN, timeout, postgres.PoolOptions{})
	if err != nil {
		return legacyimport.Report{}, fmt.Errorf("连接旧库失败：%w", err)
	}
	defer legacyStore.Close()
	personaFiles := append([]string(nil), flags.personaFiles...)
	if len(personaFiles) == 0 && strings.TrimSpace(cfg.Persona.Dir) != "" {
		candidate := filepath.Join(cfg.Persona.Dir, "knowledge", "soul-memories.md")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			personaFiles = append(personaFiles, candidate)
		}
	}
	var src legacyimport.Source = postgres.NewLegacySource(legacyStore.DB)
	if len(personaFiles) > 0 {
		src = legacyimport.CompositeSource{Base: src, PersonaFiles: personaFiles}
	}
	importer, err := legacyimport.NewImporter(
		src, target.Memory, target.Viewer,
		target.LegacyImport, time.Now,
	)
	if err != nil {
		return legacyimport.Report{}, err
	}
	return importer.Run(ctx, legacyimport.Options{DryRun: flags.dryRun})
}

func parseArgs(args []string) (string, string, error) {
	command := "run"
	configPath := strings.TrimSpace(os.Getenv("FISH_CONFIG"))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-config" || arg == "--config":
			if i+1 >= len(args) {
				return "", "", errors.New("--config 需要路径")
			}
			i++
			configPath = args[i]
		case strings.HasPrefix(arg, "--config="):
			configPath = strings.TrimPrefix(arg, "--config=")
		case arg == "-h" || arg == "--help":
			command = "help"
		case arg == "-v" || arg == "--version":
			command = "version"
		case strings.HasPrefix(arg, "-"):
			return "", "", fmt.Errorf("未知参数 %s", arg)
		default:
			command = arg
		}
	}
	if configPath == "" {
		configPath = "config/fishd.toml"
	}
	return command, configPath, nil
}

func runMigrate(ctx context.Context, cfg configv2.Config) error {
	dsn, err := cfg.DSN()
	if err != nil {
		return err
	}
	store, err := postgres.Open(ctx, dsn, time.Duration(cfg.DB.TimeoutSeconds)*time.Second, postgres.PoolOptions{
		MaxOpen: cfg.DB.MaxOpen, MaxIdle: cfg.DB.MaxIdle,
		MaxLifetime: time.Duration(cfg.DB.ConnMaxLifetimeSeconds) * time.Second,
	})
	if err != nil {
		return err
	}
	defer store.Close()
	if err := postgres.Migrate(ctx, store.DB); err != nil {
		return err
	}
	return postgres.Ready(ctx, store.DB)
}
