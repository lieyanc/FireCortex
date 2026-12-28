package setup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lieyanc/FireCortex/backend/internal/infra/config"
	"github.com/lieyanc/FireCortex/backend/internal/infra/dockermgr"
	managedports "github.com/lieyanc/FireCortex/backend/internal/ports/managedinfra"
)

type stubDockerClient struct {
	containers map[string]*managedports.ContainerInfo
	images     map[string]bool
}

func (s *stubDockerClient) Host() string { return "unix:///stub/docker.sock" }
func (s *stubDockerClient) Ping(context.Context) (managedports.DaemonInfo, error) {
	return managedports.DaemonInfo{Available: true, ServerVersion: "27.4.0"}, nil
}
func (s *stubDockerClient) EnsureNetwork(context.Context, string) error { return nil }
func (s *stubDockerClient) InspectImage(_ context.Context, img string) (bool, error) {
	return s.images[img], nil
}
func (s *stubDockerClient) PullImage(_ context.Context, img string, onProgress func(managedports.PullProgress)) error {
	if s.images == nil {
		s.images = map[string]bool{}
	}
	s.images[img] = true
	if onProgress != nil {
		onProgress(managedports.PullProgress{
			Image:       img,
			Phase:       "downloading",
			Status:      "Downloading",
			Current:     50 * 1024 * 1024,
			Total:       100 * 1024 * 1024,
			LayersDone:  1,
			LayersTotal: 3,
			Percent:     40,
		})
		onProgress(managedports.PullProgress{
			Image:       img,
			Phase:       "extracting",
			Status:      "Extracting",
			Current:     100 * 1024 * 1024,
			Total:       100 * 1024 * 1024,
			LayersDone:  2,
			LayersTotal: 3,
			Percent:     88,
		})
		onProgress(managedports.PullProgress{
			Image:       img,
			Phase:       "done",
			Status:      "Pull complete",
			Current:     100 * 1024 * 1024,
			Total:       100 * 1024 * 1024,
			LayersDone:  3,
			LayersTotal: 3,
			Percent:     100,
		})
	}
	return nil
}
func (s *stubDockerClient) InspectContainer(_ context.Context, name string) (*managedports.ContainerInfo, error) {
	return s.containers[name], nil
}
func (s *stubDockerClient) CreateContainer(_ context.Context, spec managedports.ContainerSpec) (string, error) {
	if s.containers == nil {
		s.containers = map[string]*managedports.ContainerInfo{}
	}
	s.containers[spec.Name] = &managedports.ContainerInfo{ID: "id-" + spec.Name, Name: spec.Name, Image: spec.Image, Running: false}
	return "id-" + spec.Name, nil
}
func (s *stubDockerClient) StartContainer(_ context.Context, nameOrID string) error {
	for _, c := range s.containers {
		if c.ID == nameOrID || c.Name == nameOrID {
			c.Running = true
			c.Status = "running"
		}
	}
	return nil
}
func (s *stubDockerClient) UpdateRestartPolicy(context.Context, string, string) error { return nil }
func (s *stubDockerClient) StopContainer(context.Context, string, int) error          { return nil }
func (s *stubDockerClient) RestartContainer(context.Context, string, int) error       { return nil }
func (s *stubDockerClient) RemoveContainer(context.Context, string, bool) error       { return nil }
func (s *stubDockerClient) ContainerStats(context.Context, string) (managedports.ContainerStats, error) {
	return managedports.ContainerStats{}, nil
}
func (s *stubDockerClient) TailLogs(context.Context, string, int) (string, error) { return "", nil }
func (s *stubDockerClient) Exec(_ context.Context, _ string, cmd []string, _ []string) (managedports.ExecResult, error) {
	if len(cmd) > 0 && cmd[0] == "redis-cli" {
		return managedports.ExecResult{ExitCode: 0, Stdout: "PONG"}, nil
	}
	return managedports.ExecResult{ExitCode: 0, Stdout: "accepting connections"}, nil
}
func (s *stubDockerClient) ExecStreamStdout(_ context.Context, _ string, _ []string, _ []string, _ io.Writer) (string, int, error) {
	return "", 0, nil
}
func (s *stubDockerClient) ExecWithStdin(_ context.Context, _ string, _ []string, _ []string, _ io.Reader) (managedports.ExecResult, error) {
	return managedports.ExecResult{ExitCode: 0}, nil
}

type stubHostOps struct {
	*dockermgr.HostAdapter
	client managedports.DockerClient
}

func (s *stubHostOps) NewDockerClient(string) (managedports.DockerClient, error) {
	return s.client, nil
}

type stubSetupInfra struct{}

func (stubSetupInfra) ProbePostgres(context.Context, string) (managedports.PostgresProbeResult, error) {
	return managedports.PostgresProbeResult{ServerVersion: "18", VectorAvailable: true}, nil
}
func (stubSetupInfra) ProbeRedis(context.Context, managedports.RedisProbeInput) error { return nil }
func (stubSetupInfra) InitDBAndAdmin(context.Context, managedports.InitDBAdminInput) (bool, error) {
	return false, nil
}

func TestSetupServiceTokenAndApplyManagedFlow(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	managedDir := filepath.Join(dir, "managed")

	completedCh := make(chan struct{}, 1)
	stubClient := &stubDockerClient{containers: map[string]*managedports.ContainerInfo{}}
	svc, err := NewService(config.Config{
		HTTPPort:             "8080",
		ManagedNetwork:       "firecortex-network",
		ManagedDataDir:       managedDir,
		ManagedPostgresImage: "pgvector/pgvector:pg18-trixie",
		ManagedPostgresPort:  5432,
		ManagedRedisImage:    "redis:7-alpine",
		ManagedRedisPort:     6379,
	}, cfgPath, Dependencies{
		Host:  &stubHostOps{HostAdapter: dockermgr.NewHostOps(), client: stubClient},
		Infra: stubSetupInfra{},
	}, func() {
		completedCh <- struct{}{}
	})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer svc.CleanupTokenFile()

	info, err := os.Stat(svc.TokenFilePath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 token file, err=%v mode=%v", err, info)
	}

	if _, err := svc.VerifyToken("wrong-token"); err != ErrInvalidToken {
		t.Fatalf("expected ErrInvalidToken, got %v", err)
	}
	sessionID, err := svc.VerifyToken(svc.Token())
	if err != nil || sessionID == "" {
		t.Fatalf("VerifyToken failed: session=%q err=%v", sessionID, err)
	}
	if !svc.ValidateAuth(sessionID, "") || !svc.ValidateAuth("", svc.Token()) || svc.ValidateAuth("bad", "") {
		t.Fatal("ValidateAuth returned unexpected result")
	}

	if _, err := svc.StartApply(t.Context(), ApplyInput{
		DatabaseMode:  "managed",
		CacheMode:     "managed_redis",
		DataDir:       managedDir,
		Env:           "prod",
		PublicBaseURL: "http://127.0.0.1:8080",
		AdminUsername: "owner",
		AdminPassword: "password123",
	}); err == nil {
		t.Fatal("expected prod non-https URL to be rejected")
	}

	job, err := svc.StartApply(t.Context(), ApplyInput{
		DatabaseMode:  "managed",
		CacheMode:     "managed_redis",
		DataDir:       managedDir,
		ComposeSync:   true,
		Env:           "prod",
		PublicBaseURL: "https://chat.example.com",
		AdminUsername: "owner",
		AdminPassword: "password123",
	})
	if err != nil || job.JobID == "" {
		t.Fatalf("StartApply failed: job=%+v err=%v", job, err)
	}

	select {
	case <-completedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for setup completion; current job=%+v", svc.CurrentJob())
	}

	finalJob := svc.CurrentJob()
	if finalJob.State != "done" || finalJob.ComposePath == "" {
		t.Fatalf("unexpected final job: %+v", finalJob)
	}
	// Pull ticks for each image should coalesce in-place into a single history event per image.
	pullEventsByStep := map[string]int{}
	prevPct := 0
	for _, evt := range finalJob.Events {
		if evt.Percent < prevPct {
			t.Fatalf("setup job percent regressed from %d to %d at %+v", prevPct, evt.Percent, evt)
		}
		prevPct = evt.Percent
		if evt.Pull != nil {
			pullEventsByStep[evt.Step]++
			if evt.Substep != "pull" || evt.Pull.Phase != "done" || evt.Pull.Percent != 100 || evt.Pull.LayersTotal != 3 {
				t.Fatalf("unexpected coalesced pull event: %+v (pull=%+v)", evt, evt.Pull)
			}
		}
	}
	if pullEventsByStep["postgres"] != 1 || pullEventsByStep["redis"] != 1 {
		t.Fatalf("expected 1 coalesced pull event per service, got %+v", pullEventsByStep)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("expected config.json to be written: %v", err)
	}
	composeRaw, err := os.ReadFile(filepath.Join(managedDir, dockermgr.ComposeFileName))
	if err != nil {
		t.Fatalf("expected docker-compose.yml to be written: %v", err)
	}
	if !strings.Contains(string(composeRaw), `"${FIRECORTEX_POSTGRES_DATA_DIR}:/var/lib/postgresql"`) {
		t.Fatalf("expected PG 18 compose volume mount, got:\n%s", composeRaw)
	}
	if _, err := os.Stat(svc.TokenFilePath()); !os.IsNotExist(err) {
		t.Fatalf("expected temporary setup token file to be cleaned up, err=%v", err)
	}
}

func TestSetupRejectsCrossMajorPGAdoptionAndAllowsMatchingImage(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	managedDir := filepath.Join(dir, "managed")
	pgDir := filepath.Join(managedDir, "postgres", "pgdata")
	if err := os.MkdirAll(pgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pgDir, "PG_VERSION"), []byte("16\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(config.Config{
		HTTPPort:             "8080",
		ManagedNetwork:       "firecortex-network",
		ManagedDataDir:       managedDir,
		ManagedPostgresImage: config.DefaultManagedPostgresImage,
		ManagedPostgresPort:  5432,
		ManagedRedisImage:    "redis:7-alpine",
		ManagedRedisPort:     6379,
	}, cfgPath, Dependencies{
		Host:  &stubHostOps{HostAdapter: dockermgr.NewHostOps(), client: &stubDockerClient{}},
		Infra: stubSetupInfra{},
	}, nil)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer svc.CleanupTokenFile()

	// Adopting a PG 16 directory with default PG 18 image must be rejected.
	_, err = svc.StartApply(t.Context(), ApplyInput{
		DatabaseMode:        "managed",
		CacheMode:           "memory",
		DataDir:             managedDir,
		AdoptExistingPGData: true,
		Env:                 "dev",
	})
	if err == nil || !strings.Contains(err.Error(), "major version 16") {
		t.Fatalf("expected major version mismatch error, got %v", err)
	}

	// Explicitly selecting matching pg16 image passes validation.
	normalized, dirInfo, err := svc.validateAndNormalizeApply(ApplyInput{
		DatabaseMode:        "managed",
		CacheMode:           "memory",
		DataDir:             managedDir,
		PostgresImage:       "pgvector/pgvector:pg16",
		AdoptExistingPGData: true,
		Env:                 "dev",
	})
	if err != nil {
		t.Fatalf("expected matching pg16 image to validate, got %v", err)
	}
	if normalized.PostgresImage != "pgvector/pgvector:pg16" || dirInfo.PGVersion != "16" {
		t.Fatalf("unexpected validation output: image=%q pgVersion=%q", normalized.PostgresImage, dirInfo.PGVersion)
	}
}
