package managedinfra

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	managedports "github.com/lieyanc/FireCortex/backend/internal/ports/managedinfra"
	"go.uber.org/zap"
)

const (
	defaultPGUser     = "firecortex"
	defaultPGDatabase = "firecortex"
	coreReadyTimeout  = 90 * time.Second
)

var (
	pgReadyPollInterval     = 1 * time.Second
	redisReadyPollInterval  = 500 * time.Millisecond
	containerCrashLoopGrace = 10 * time.Second
)

// PullDetail 描述镜像拉取阶段的聚合进度（领域对象，无协议标签）。
type PullDetail struct {
	Image        string
	Phase        string // resolving | downloading | extracting | done
	CurrentBytes int64
	TotalBytes   int64
	LayersDone   int
	LayersTotal  int
	Percent      int
}

// ProgressEvent 描述核心基础设施编排过程中的实时步骤事件（领域对象，无协议标签）。
type ProgressEvent struct {
	Step      string
	Service   string
	Message   string
	Percent   int
	Status    string // running | done | failed
	Pull      *PullDetail
	Timestamp time.Time
}

// ProgressFunc 是进度回调函数签名。
type ProgressFunc func(ProgressEvent)

func clonePullDetail(in *PullDetail) *PullDetail {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func pullDetailFromPort(image string, p managedports.PullProgress) *PullDetail {
	img := strings.TrimSpace(p.Image)
	if img == "" {
		img = strings.TrimSpace(image)
	}
	pct := p.Percent
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	phase := strings.TrimSpace(p.Phase)
	if phase == "" {
		lower := strings.ToLower(strings.TrimSpace(p.Status))
		switch {
		case pct >= 100 || strings.Contains(lower, "pull complete") || strings.Contains(lower, "already exists"):
			phase = "done"
		case strings.Contains(lower, "extract"):
			phase = "extracting"
		case strings.Contains(lower, "download") || p.Total > 0:
			phase = "downloading"
		default:
			phase = "resolving"
		}
	}
	return &PullDetail{
		Image:        img,
		Phase:        phase,
		CurrentBytes: p.Current,
		TotalBytes:   p.Total,
		LayersDone:   p.LayersDone,
		LayersTotal:  p.LayersTotal,
		Percent:      pct,
	}
}

func formatByteSize(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	val := float64(bytes)
	idx := 0
	for val >= 1024 && idx < len(units)-1 {
		val /= 1024
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%d B", bytes)
	}
	return fmt.Sprintf("%.1f %s", val, units[idx])
}

// FormatPullMessage 将结构化拉取进度格式化为简洁的单行日志文案。
func FormatPullMessage(detail PullDetail) string {
	var meta []string
	if detail.TotalBytes > 0 {
		if detail.Phase == "done" {
			meta = append(meta, formatByteSize(detail.TotalBytes))
		} else {
			meta = append(meta, fmt.Sprintf("%s / %s", formatByteSize(detail.CurrentBytes), formatByteSize(detail.TotalBytes)))
		}
	}
	if detail.LayersTotal > 0 {
		meta = append(meta, fmt.Sprintf("%d/%d layers", detail.LayersDone, detail.LayersTotal))
	}

	switch detail.Phase {
	case "done":
		if len(meta) > 0 {
			return fmt.Sprintf("Image %s ready (%s)", detail.Image, strings.Join(meta, ", "))
		}
		return fmt.Sprintf("Image %s ready", detail.Image)
	case "extracting":
		if len(meta) > 0 {
			return fmt.Sprintf("Pulling %s — Extracting %d%% (%s)", detail.Image, detail.Percent, strings.Join(meta, ", "))
		}
		return fmt.Sprintf("Pulling %s — Extracting %d%%", detail.Image, detail.Percent)
	case "downloading":
		if len(meta) > 0 {
			return fmt.Sprintf("Pulling %s — Downloading %d%% (%s)", detail.Image, detail.Percent, strings.Join(meta, ", "))
		}
		return fmt.Sprintf("Pulling %s — Downloading %d%%", detail.Image, detail.Percent)
	default:
		return fmt.Sprintf("Pulling %s — Resolving manifest...", detail.Image)
	}
}

// GenerateStrongPassword 生成适合 PostgreSQL / Redis 的高强度随机密码。
func GenerateStrongPassword() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random password: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// BuildPostgresDSN 构造带安全 URL 编码与默认时区的 PostgreSQL 连接串。
func BuildPostgresDSN(host string, port int, user, password, dbName string) string {
	if strings.TrimSpace(host) == "" {
		host = "127.0.0.1"
	}
	if port <= 0 {
		port = 5432
	}
	if strings.TrimSpace(user) == "" {
		user = defaultPGUser
	}
	if strings.TrimSpace(dbName) == "" {
		dbName = defaultPGDatabase
	}
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(user, password),
		Host:   fmt.Sprintf("%s:%d", host, port),
		Path:   "/" + dbName,
	}
	q := u.Query()
	q.Set("sslmode", "disable")
	q.Set("TimeZone", "Asia/Shanghai")
	u.RawQuery = q.Encode()
	return u.String()
}

// ParsePostgresDSN 从 URL 格式或 key=value 格式的 DSN 中解析 user、password 与 dbname。
func ParsePostgresDSN(dsn string) (user, password, dbName string) {
	trimmed := strings.TrimSpace(dsn)
	user = defaultPGUser
	dbName = defaultPGDatabase
	if trimmed == "" {
		return user, "", dbName
	}

	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		if parsed, err := url.Parse(trimmed); err == nil {
			if parsed.User != nil {
				if u := parsed.User.Username(); u != "" {
					user = u
				}
				if p, ok := parsed.User.Password(); ok {
					password = p
				}
			}
			if db := strings.TrimPrefix(parsed.Path, "/"); db != "" {
				dbName = db
			}
			return user, password, dbName
		}
	}

	for _, token := range splitKVTokens(trimmed) {
		k, v, ok := strings.Cut(token, "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, "'\"")
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "user":
			if v != "" {
				user = v
			}
		case "password":
			password = v
		case "dbname":
			if v != "" {
				dbName = v
			}
		}
	}
	return user, password, dbName
}

func splitKVTokens(input string) []string {
	var tokens []string
	var cur strings.Builder
	inQuote := rune(0)
	escaped := false

	for _, r := range input {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && inQuote != 0 {
			escaped = true
			continue
		}
		if inQuote != 0 {
			if r == inQuote {
				inQuote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			inQuote = r
			continue
		}
		if r == ' ' || r == '\t' || r == '\n' {
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// inspectCoreContainer 同时迁移旧版 FireCortex 托管容器的默认重启策略。
func inspectCoreContainer(ctx context.Context, client managedports.DockerClient, spec managedports.ContainerSpec, service string) (*managedports.ContainerInfo, error) {
	ctr, err := client.InspectContainer(ctx, spec.Name)
	if err != nil || ctr == nil {
		return ctr, err
	}
	if ctr.RestartPolicy == "unless-stopped" && ctr.Labels[managedports.ManagedLabelKey] == "true" && ctr.Labels[managedports.ServiceLabelKey] == service {
		if err := client.UpdateRestartPolicy(ctx, ctr.ID, spec.RestartPolicy); err != nil {
			return nil, fmt.Errorf("update %s restart policy: %w", spec.Name, err)
		}
	}
	return ctr, nil
}

// EnsurePostgres 确保托管的 PostgreSQL + pgvector 容器处于运行态并通过 pg_isready 探活。
func EnsurePostgres(
	ctx context.Context,
	client managedports.DockerClient,
	spec managedports.ContainerSpec,
	pgUser string,
	pgDatabase string,
	onProgress ProgressFunc,
) error {
	emit := func(step, msg string, pct int, status string, pull *PullDetail) {
		if onProgress != nil {
			onProgress(ProgressEvent{
				Step:      step,
				Service:   managedports.CoreServicePostgres,
				Message:   msg,
				Percent:   pct,
				Status:    status,
				Pull:      clonePullDetail(pull),
				Timestamp: time.Now().UTC(),
			})
		}
	}

	if err := client.EnsureNetwork(ctx, spec.Network); err != nil {
		emit("network", "Failed to create Docker network: "+err.Error(), 0, "failed", nil)
		return fmt.Errorf("ensure docker network %q: %w", spec.Network, err)
	}

	existing, err := inspectCoreContainer(ctx, client, spec, managedports.CoreServicePostgres)
	if err != nil {
		emit("inspect", "Failed to prepare PostgreSQL container: "+err.Error(), 0, "failed", nil)
		return err
	}

	switch {
	case existing == nil:
		present, inspectErr := client.InspectImage(ctx, spec.Image)
		if inspectErr != nil {
			emit("pull", "Failed to inspect PostgreSQL image: "+inspectErr.Error(), 0, "failed", nil)
			return inspectErr
		}
		if !present {
			initialPull := &PullDetail{Image: spec.Image, Phase: "resolving"}
			emit("pull", FormatPullMessage(*initialPull), 5, "running", initialPull)
			lastPull := *initialPull
			if pullErr := client.PullImage(ctx, spec.Image, func(p managedports.PullProgress) {
				detail := pullDetailFromPort(spec.Image, p)
				lastPull = *detail
				mappedPct := 5 + (detail.Percent * 70 / 100)
				emit("pull", FormatPullMessage(*detail), mappedPct, "running", detail)
			}); pullErr != nil {
				emit("pull", "Failed to pull PostgreSQL image: "+pullErr.Error(), 0, "failed", nil)
				return pullErr
			}
			lastPull.Phase = "done"
			lastPull.Percent = 100
			if lastPull.TotalBytes > 0 {
				lastPull.CurrentBytes = lastPull.TotalBytes
			}
			if lastPull.LayersTotal > 0 {
				lastPull.LayersDone = lastPull.LayersTotal
			}
			emit("pull", FormatPullMessage(lastPull), 75, "done", &lastPull)
		}
		emit("create", "Creating and starting PostgreSQL container...", 80, "running", nil)
		id, createErr := client.CreateContainer(ctx, spec)
		if createErr != nil {
			emit("create", "Failed to create PostgreSQL container: "+createErr.Error(), 0, "failed", nil)
			return createErr
		}
		if startErr := client.StartContainer(ctx, id); startErr != nil {
			emit("start", "Failed to start PostgreSQL container: "+startErr.Error(), 0, "failed", nil)
			return startErr
		}
	case strings.EqualFold(existing.Status, "restarting"):
		emit("start", "Restarting existing PostgreSQL container...", 75, "running", nil)
		if restartErr := client.RestartContainer(ctx, existing.ID, 10); restartErr != nil {
			emit("start", "Failed to restart PostgreSQL container: "+restartErr.Error(), 0, "failed", nil)
			return restartErr
		}
	case !existing.Running:
		emit("start", "Starting existing stopped PostgreSQL container...", 75, "running", nil)
		if startErr := client.StartContainer(ctx, existing.ID); startErr != nil {
			emit("start", "Failed to start PostgreSQL container: "+startErr.Error(), 0, "failed", nil)
			return startErr
		}
	default:
		emit("start", "PostgreSQL container is already running", 80, "running", nil)
	}

	emit("health", "Waiting for PostgreSQL readiness...", 88, "running", nil)
	if err := waitForPostgresReady(ctx, client, spec.Name, pgUser, pgDatabase, coreReadyTimeout); err != nil {
		emit("health", "PostgreSQL readiness failed: "+err.Error(), 0, "failed", nil)
		return err
	}
	emit("health", "PostgreSQL + pgvector is ready", 100, "done", nil)
	return nil
}

// EnsureRedis 确保托管的 Redis 容器处于运行态并通过 PING 探活。
func EnsureRedis(
	ctx context.Context,
	client managedports.DockerClient,
	spec managedports.ContainerSpec,
	password string,
	onProgress ProgressFunc,
) error {
	emit := func(step, msg string, pct int, status string, pull *PullDetail) {
		if onProgress != nil {
			onProgress(ProgressEvent{
				Step:      step,
				Service:   managedports.CoreServiceRedis,
				Message:   msg,
				Percent:   pct,
				Status:    status,
				Pull:      clonePullDetail(pull),
				Timestamp: time.Now().UTC(),
			})
		}
	}

	if err := client.EnsureNetwork(ctx, spec.Network); err != nil {
		emit("network", "Failed to create Docker network: "+err.Error(), 0, "failed", nil)
		return fmt.Errorf("ensure docker network %q: %w", spec.Network, err)
	}

	existing, err := inspectCoreContainer(ctx, client, spec, managedports.CoreServiceRedis)
	if err != nil {
		emit("inspect", "Failed to prepare Redis container: "+err.Error(), 0, "failed", nil)
		return err
	}

	switch {
	case existing == nil:
		present, inspectErr := client.InspectImage(ctx, spec.Image)
		if inspectErr != nil {
			emit("pull", "Failed to inspect Redis image: "+inspectErr.Error(), 0, "failed", nil)
			return inspectErr
		}
		if !present {
			initialPull := &PullDetail{Image: spec.Image, Phase: "resolving"}
			emit("pull", FormatPullMessage(*initialPull), 5, "running", initialPull)
			lastPull := *initialPull
			if pullErr := client.PullImage(ctx, spec.Image, func(p managedports.PullProgress) {
				detail := pullDetailFromPort(spec.Image, p)
				lastPull = *detail
				mappedPct := 5 + (detail.Percent * 70 / 100)
				emit("pull", FormatPullMessage(*detail), mappedPct, "running", detail)
			}); pullErr != nil {
				emit("pull", "Failed to pull Redis image: "+pullErr.Error(), 0, "failed", nil)
				return pullErr
			}
			lastPull.Phase = "done"
			lastPull.Percent = 100
			if lastPull.TotalBytes > 0 {
				lastPull.CurrentBytes = lastPull.TotalBytes
			}
			if lastPull.LayersTotal > 0 {
				lastPull.LayersDone = lastPull.LayersTotal
			}
			emit("pull", FormatPullMessage(lastPull), 75, "done", &lastPull)
		}
		emit("create", "Creating and starting Redis container...", 80, "running", nil)
		id, createErr := client.CreateContainer(ctx, spec)
		if createErr != nil {
			emit("create", "Failed to create Redis container: "+createErr.Error(), 0, "failed", nil)
			return createErr
		}
		if startErr := client.StartContainer(ctx, id); startErr != nil {
			emit("start", "Failed to start Redis container: "+startErr.Error(), 0, "failed", nil)
			return startErr
		}
	case strings.EqualFold(existing.Status, "restarting"):
		emit("start", "Restarting existing Redis container...", 75, "running", nil)
		if restartErr := client.RestartContainer(ctx, existing.ID, 10); restartErr != nil {
			emit("start", "Failed to restart Redis container: "+restartErr.Error(), 0, "failed", nil)
			return restartErr
		}
	case !existing.Running:
		emit("start", "Starting existing stopped Redis container...", 75, "running", nil)
		if startErr := client.StartContainer(ctx, existing.ID); startErr != nil {
			emit("start", "Failed to start Redis container: "+startErr.Error(), 0, "failed", nil)
			return startErr
		}
	default:
		emit("start", "Redis container is already running", 80, "running", nil)
	}

	emit("health", "Waiting for Redis readiness...", 88, "running", nil)
	if err := waitForRedisReady(ctx, client, spec.Name, password, coreReadyTimeout); err != nil {
		emit("health", "Redis readiness failed: "+err.Error(), 0, "failed", nil)
		return err
	}
	emit("health", "Redis cache service is ready", 100, "done", nil)
	return nil
}

func waitForPostgresReady(ctx context.Context, client managedports.DockerClient, containerName, user, dbName string, timeout time.Duration) error {
	if strings.TrimSpace(user) == "" {
		user = defaultPGUser
	}
	if strings.TrimSpace(dbName) == "" {
		dbName = defaultPGDatabase
	}
	deadline := time.Now().Add(timeout)
	var lastErr string
	var restartingSince time.Time
	for {
		res, err := client.Exec(ctx, containerName, []string{"pg_isready", "-U", user, "-d", dbName}, nil)
		if err == nil && res.ExitCode == 0 {
			return nil
		}
		if err != nil {
			lastErr = err.Error()
			if crashErr := checkContainerCrashState(ctx, client, "postgres", containerName, &restartingSince); crashErr != nil {
				return crashErr
			}
		} else {
			restartingSince = time.Time{}
			lastErr = strings.TrimSpace(res.Stdout + " " + res.Stderr)
		}
		if time.Now().After(deadline) {
			if lastErr == "" {
				lastErr = "pg_isready did not succeed in time"
			}
			return formatContainerNotReadyError(ctx, client, "postgres", containerName, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pgReadyPollInterval):
		}
	}
}

func waitForRedisReady(ctx context.Context, client managedports.DockerClient, containerName, password string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var env []string
	if password != "" {
		env = []string{"REDISCLI_AUTH=" + password}
	}
	var lastErr string
	var restartingSince time.Time
	for {
		res, err := client.Exec(ctx, containerName, []string{"redis-cli", "ping"}, env)
		if err == nil && res.ExitCode == 0 && strings.Contains(strings.ToUpper(res.Stdout), "PONG") {
			return nil
		}
		if err != nil {
			lastErr = err.Error()
			if crashErr := checkContainerCrashState(ctx, client, "redis", containerName, &restartingSince); crashErr != nil {
				return crashErr
			}
		} else {
			restartingSince = time.Time{}
			lastErr = strings.TrimSpace(res.Stdout + " " + res.Stderr)
		}
		if time.Now().After(deadline) {
			if lastErr == "" {
				lastErr = "redis ping did not return PONG"
			}
			return formatContainerNotReadyError(ctx, client, "redis", containerName, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(redisReadyPollInterval):
		}
	}
}

func checkContainerCrashState(
	ctx context.Context,
	client managedports.DockerClient,
	serviceLabel string,
	containerName string,
	restartingSince *time.Time,
) error {
	info, err := client.InspectContainer(ctx, containerName)
	if err != nil || info == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(info.Status)) {
	case "exited", "dead":
		return formatContainerNotReadyError(ctx, client, serviceLabel, containerName, "container status is "+info.Status)
	case "restarting":
		if restartingSince.IsZero() {
			*restartingSince = time.Now()
			return nil
		}
		if time.Since(*restartingSince) >= containerCrashLoopGrace {
			return formatContainerNotReadyError(ctx, client, serviceLabel, containerName, "container is crash-looping (restarting)")
		}
	default:
		*restartingSince = time.Time{}
	}
	return nil
}

func formatContainerNotReadyError(ctx context.Context, client managedports.DockerClient, serviceLabel, containerName, reason string) error {
	snippet := recentContainerLogSnippet(ctx, client, containerName)
	if snippet != "" {
		return fmt.Errorf("%s container %q not ready: %s; recent logs: %s", serviceLabel, containerName, reason, snippet)
	}
	return fmt.Errorf("%s container %q not ready: %s", serviceLabel, containerName, reason)
}

func recentContainerLogSnippet(ctx context.Context, client managedports.DockerClient, containerName string) string {
	raw, err := client.TailLogs(ctx, containerName, 20)
	if err != nil || strings.TrimSpace(raw) == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var unique []string
	seen := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		cleaned := stripDockerLogTimestamp(strings.TrimSpace(line))
		if cleaned == "" {
			continue
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		unique = append(unique, cleaned)
	}
	if len(unique) == 0 {
		return ""
	}
	if len(unique) > 5 {
		unique = unique[len(unique)-5:]
	}
	joined := strings.Join(unique, " | ")
	const maxLen = 500
	if len(joined) > maxLen {
		return joined[len(joined)-maxLen:]
	}
	return joined
}

func stripDockerLogTimestamp(line string) string {
	idx := strings.IndexByte(line, ' ')
	if idx <= 0 {
		return line
	}
	if _, err := time.Parse(time.RFC3339Nano, line[:idx]); err != nil {
		return line
	}
	return strings.TrimSpace(line[idx+1:])
}

func validateManagedPostgresDir(cfg config.Config, hostOps managedports.HostOps) error {
	dir := hostOps.InspectManagedRoot(cfg.EffectiveManagedDataDir(), cfg.ManagedPostgresDataDir, cfg.ManagedRedisDataDir, cfg.ManagedBackupDir)
	if !dir.Valid {
		return fmt.Errorf("managed directory check failed: %s", dir.Reason)
	}
	return managedports.ValidatePostgresImageForDataVersion(cfg.ManagedPostgresImage, dir.PGVersion)
}

// EnsureStartupCoreServices 在正式模式连接数据库/缓存前执行启动自愈：
// 若配置启用了托管 PostgreSQL 或 Redis，则自动确保容器运行、探活通过并同步 compose 文件。
func EnsureStartupCoreServices(ctx context.Context, cfg config.Config, hostOps managedports.HostOps, log *zap.Logger) error {
	if !cfg.HasManagedCoreServices() {
		return nil
	}
	if hostOps == nil {
		return errors.New("managed host ops adapter is nil")
	}

	client, err := hostOps.NewDockerClient(cfg.EffectiveManagedDockerHost())
	if err != nil {
		return fmt.Errorf("init docker client for managed services: %w", err)
	}
	if _, err := client.Ping(ctx); err != nil {
		return fmt.Errorf("managed services enabled, but docker daemon is unreachable: %w", err)
	}

	rootDir := cfg.EffectiveManagedDataDir()
	pgDir := cfg.EffectiveManagedPostgresDataDir()
	redisDir := cfg.EffectiveManagedRedisDataDir()
	backupDir := cfg.EffectiveManagedBackupDir()
	servicesDir := cfg.EffectiveManagedServicesDir()

	if err := hostOps.PrepareManagedDirs(rootDir, pgDir, redisDir, backupDir, servicesDir); err != nil {
		return fmt.Errorf("prepare managed directories: %w", err)
	}

	composeState := managedports.ComposeState{
		Network:        cfg.EffectiveManagedNetwork(),
		RegistryMirror: cfg.ManagedRegistryMirror,
	}

	var lastLoggedPullService, lastLoggedPullPhase string
	lastLoggedPullPct := -20
	onLog := func(evt ProgressEvent) {
		if log == nil {
			return
		}
		if evt.Pull != nil && evt.Status == "running" {
			samePull := evt.Service == lastLoggedPullService && evt.Pull.Phase == lastLoggedPullPhase
			if samePull && evt.Pull.Percent-lastLoggedPullPct < 20 {
				return
			}
			lastLoggedPullService = evt.Service
			lastLoggedPullPhase = evt.Pull.Phase
			lastLoggedPullPct = evt.Pull.Percent
		}
		log.Info("managed_core_service",
			zap.String("service", evt.Service),
			zap.String("step", evt.Step),
			zap.String("status", evt.Status),
			zap.String("message", evt.Message),
		)
	}

	if cfg.ManagedPostgresEnabled {
		if err := validateManagedPostgresDir(cfg, hostOps); err != nil {
			return err
		}
		user, password, dbName := ParsePostgresDSN(cfg.PostgresDSN)
		pgCfg := managedports.PostgresContainerConfig{
			Image:          cfg.ManagedPostgresImage,
			RegistryMirror: cfg.ManagedRegistryMirror,
			Network:        cfg.EffectiveManagedNetwork(),
			Port:           cfg.ManagedPostgresPort,
			DataDir:        pgDir,
			User:           user,
			Password:       password,
			Database:       dbName,
			MemoryLimitMB:  cfg.ManagedPostgresMemoryLimitMB,
		}
		if err := EnsurePostgres(ctx, client, hostOps.PostgresSpec(pgCfg), user, dbName, onLog); err != nil {
			return err
		}
		composeState.Postgres = &pgCfg
	}

	if cfg.ManagedRedisEnabled && strings.EqualFold(strings.TrimSpace(cfg.CacheDriver), "redis") {
		rdCfg := managedports.RedisContainerConfig{
			Image:          cfg.ManagedRedisImage,
			RegistryMirror: cfg.ManagedRegistryMirror,
			Network:        cfg.EffectiveManagedNetwork(),
			Port:           cfg.ManagedRedisPort,
			DataDir:        redisDir,
			Password:       cfg.RedisPassword,
			MemoryLimitMB:  cfg.ManagedRedisMemoryLimitMB,
		}
		if err := EnsureRedis(ctx, client, hostOps.RedisSpec(rdCfg), cfg.RedisPassword, onLog); err != nil {
			return err
		}
		composeState.Redis = &rdCfg
	}

	if cfg.ManagedComposeSync && (composeState.Postgres != nil || composeState.Redis != nil) {
		err := collectComposeSidecars(ctx, cfg, client, &composeState)
		if err == nil {
			_, _, err = hostOps.SyncComposeFiles(rootDir, composeState)
		}
		if err != nil && log != nil {
			log.Warn("sync_compose_files_failed", zap.Error(err))
		}
	}
	return nil
}

// CheckPortAvailable 在本机回环地址探测指定端口是否被占用。
func CheckPortAvailable(port int) error {
	if port <= 0 || port > 65535 {
		return errors.New("port out of range (1-65535)")
	}
	return checkLoopbackPort(port)
}
