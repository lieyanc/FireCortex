//go:build cgo

package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	"github.com/lieyanc/FireCortex/backend/internal/infra/persistence/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openTestSQLiteRepo(t *testing.T) *Repo {
	t.Helper()
	dbName := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	db, err := gorm.Open(sqlite.Open("file:"+dbName+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.AgentRun{}, &models.AgentTrajectoryEvent{}, &models.AgentApproval{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	return NewRepo(db)
}

func TestResolveApprovalRejectsExpiredPendingRowSQLite(t *testing.T) {
	repo := openTestSQLiteRepo(t)
	ctx := context.Background()

	now := time.Now().UTC()
	expiredAt := now.Add(-30 * time.Second)
	futureAt := now.Add(5 * time.Minute)

	expiredApproval := &domainagent.Approval{
		ApprovalID: "agapr_sql_expired",
		RunID:      "agrun_sql_1",
		UserID:     10,
		ToolName:   "send_email",
		ToolSource: domainagent.ToolSourceMCP,
		Status:     domainagent.ApprovalStatusPending,
		ExpiresAt:  &expiredAt,
		CreatedAt:  now.Add(-2 * time.Minute),
	}
	if err := repo.CreateApproval(ctx, expiredApproval); err != nil {
		t.Fatalf("CreateApproval expired: %v", err)
	}

	got, resolvedNow, err := repo.ResolveApproval(ctx, 10, expiredApproval.ApprovalID, domainagent.ApprovalStatusApproved, "too late", 10, now)
	if err != nil {
		t.Fatalf("ResolveApproval expired: %v", err)
	}
	if resolvedNow {
		t.Fatal("expired pending approval must NOT be resolved as approved")
	}
	if got.Status != domainagent.ApprovalStatusExpired {
		t.Fatalf("expected status expired, got %q", got.Status)
	}

	validApproval := &domainagent.Approval{
		ApprovalID: "agapr_sql_valid",
		RunID:      "agrun_sql_1",
		UserID:     10,
		ToolName:   "send_email",
		ToolSource: domainagent.ToolSourceMCP,
		Status:     domainagent.ApprovalStatusPending,
		ExpiresAt:  &futureAt,
		CreatedAt:  now,
	}
	if err := repo.CreateApproval(ctx, validApproval); err != nil {
		t.Fatalf("CreateApproval valid: %v", err)
	}
	got, resolvedNow, err = repo.ResolveApproval(ctx, 10, validApproval.ApprovalID, domainagent.ApprovalStatusApproved, "approved", 10, now)
	if err != nil || !resolvedNow || got.Status != domainagent.ApprovalStatusApproved {
		t.Fatalf("expected valid approval to resolve as approved; got=%+v resolvedNow=%v err=%v", got, resolvedNow, err)
	}
}
