package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	"github.com/lieyanc/FireCortex/backend/internal/infra/persistence/dberror"
	"github.com/lieyanc/FireCortex/backend/internal/infra/persistence/models"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"github.com/lieyanc/FireCortex/backend/internal/shared/pagination"
	"gorm.io/gorm"
)

const maxTrajectorySeqRetries = 5

// Repo 实现 Agent 运行、轨迹与 HITL 审批的持久化仓储。
type Repo struct {
	db *gorm.DB
}

// NewRepo 创建 Agent 仓储。
func NewRepo(db *gorm.DB) *Repo {
	return &Repo{db: db}
}

// CreateRun 创建新的 Agent 运行记录。
func (r *Repo) CreateRun(ctx context.Context, run *domainagent.Run) error {
	if run == nil || strings.TrimSpace(run.RunID) == "" || run.UserID == 0 {
		return repository.ErrInvalidInput
	}
	startedAt := run.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	status := strings.TrimSpace(run.Status)
	if status == "" {
		status = domainagent.RunStatusRunning
	}
	record := models.AgentRun{
		RunID:          strings.TrimSpace(run.RunID),
		UserID:         run.UserID,
		ConversationID: run.ConversationID,
		Status:         status,
		ModelName:      strings.TrimSpace(run.ModelName),
		Prompt:         run.Prompt,
		FinalOutput:    run.FinalOutput,
		StepCount:      run.StepCount,
		MaxSteps:       run.MaxSteps,
		ErrorMessage:   run.ErrorMessage,
		StartedAt:      startedAt,
		CompletedAt:    run.CompletedAt,
	}
	if err := r.db.WithContext(ctx).Create(&record).Error; err != nil {
		return dberror.Translate(err)
	}
	*run = runToDomain(record)
	return nil
}

// GetRunByRunID 按用户和运行 ID 查询运行记录，确保租户隔离。
func (r *Repo) GetRunByRunID(ctx context.Context, userID uint, runID string) (*domainagent.Run, error) {
	runID = strings.TrimSpace(runID)
	if userID == 0 || runID == "" {
		return nil, repository.ErrInvalidInput
	}
	var record models.AgentRun
	if err := r.db.WithContext(ctx).
		Where("run_id = ? AND user_id = ?", runID, userID).
		First(&record).Error; err != nil {
		return nil, dberror.Translate(err)
	}
	result := runToDomain(record)
	return &result, nil
}

// ListRuns 分页查询用户的 Agent 运行记录。
func (r *Repo) ListRuns(ctx context.Context, filter repository.AgentRunListFilter, offset int, limit int) ([]domainagent.Run, int64, error) {
	if filter.UserID == 0 {
		return nil, 0, repository.ErrInvalidInput
	}
	if limit <= 0 {
		limit = pagination.DefaultPageSize
	}
	if limit > pagination.MaxPageSize {
		limit = pagination.MaxPageSize
	}
	if offset < 0 {
		offset = 0
	}

	query := r.db.WithContext(ctx).Model(&models.AgentRun{}).Where("user_id = ?", filter.UserID)
	if filter.ConversationID != nil {
		query = query.Where("conversation_id = ?", *filter.ConversationID)
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		query = query.Where("status = ?", status)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, dberror.Translate(err)
	}

	items := make([]models.AgentRun, 0)
	if err := query.Order("started_at DESC, id DESC").Offset(offset).Limit(limit).Find(&items).Error; err != nil {
		return nil, 0, dberror.Translate(err)
	}

	results := make([]domainagent.Run, 0, len(items))
	for _, item := range items {
		results = append(results, runToDomain(item))
	}
	return results, total, nil
}

// UpdateRun 局部更新 Agent 运行状态与统计字段。
func (r *Repo) UpdateRun(ctx context.Context, runID string, update repository.AgentRunUpdate) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return repository.ErrInvalidInput
	}
	updates := map[string]any{}
	if update.Status != nil {
		updates["status"] = strings.TrimSpace(*update.Status)
	}
	if update.FinalOutput != nil {
		updates["final_output"] = *update.FinalOutput
	}
	if update.StepCount != nil {
		updates["step_count"] = *update.StepCount
	}
	if update.ErrorMessage != nil {
		updates["error_message"] = *update.ErrorMessage
	}
	if update.CompletedAt != nil {
		updates["completed_at"] = *update.CompletedAt
	}
	if len(updates) == 0 {
		return nil
	}
	res := r.db.WithContext(ctx).Model(&models.AgentRun{}).Where("run_id = ?", runID).Updates(updates)
	if res.Error != nil {
		return dberror.Translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return repository.ErrNotFound
	}
	return nil
}

// AppendTrajectoryEvent 为指定运行原子追加一条按 seq 严格递增的轨迹事件。
func (r *Repo) AppendTrajectoryEvent(ctx context.Context, runID string, eventType string, payloadJSON string) (*domainagent.TrajectoryEvent, error) {
	runID = strings.TrimSpace(runID)
	eventType = strings.TrimSpace(eventType)
	if runID == "" || eventType == "" {
		return nil, repository.ErrInvalidInput
	}
	if strings.TrimSpace(payloadJSON) == "" {
		payloadJSON = "{}"
	}

	var lastErr error
	for attempt := 0; attempt < maxTrajectorySeqRetries; attempt++ {
		var created models.AgentTrajectoryEvent
		err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var maxSeq int64
			if err := tx.Model(&models.AgentTrajectoryEvent{}).
				Where("run_id = ?", runID).
				Select("COALESCE(MAX(seq), 0)").
				Scan(&maxSeq).Error; err != nil {
				return dberror.Translate(err)
			}
			created = models.AgentTrajectoryEvent{
				RunID:       runID,
				Seq:         maxSeq + 1,
				EventType:   eventType,
				PayloadJSON: payloadJSON,
				CreatedAt:   time.Now().UTC(),
			}
			if err := tx.Create(&created).Error; err != nil {
				return dberror.Translate(err)
			}
			return nil
		})
		if err == nil {
			result := eventToDomain(created)
			return &result, nil
		}
		lastErr = err
		if !errors.Is(err, repository.ErrDuplicate) {
			return nil, err
		}
	}
	return nil, lastErr
}

// ListTrajectoryEvents 按 seq 游标顺序读取指定运行的轨迹事件。
func (r *Repo) ListTrajectoryEvents(ctx context.Context, runID string, afterSeq int64, limit int) ([]domainagent.TrajectoryEvent, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, repository.ErrInvalidInput
	}
	query := r.db.WithContext(ctx).Model(&models.AgentTrajectoryEvent{}).
		Where("run_id = ? AND seq > ?", runID, afterSeq).
		Order("seq ASC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	items := make([]models.AgentTrajectoryEvent, 0)
	if err := query.Find(&items).Error; err != nil {
		return nil, dberror.Translate(err)
	}
	results := make([]domainagent.TrajectoryEvent, 0, len(items))
	for _, item := range items {
		results = append(results, eventToDomain(item))
	}
	return results, nil
}

// CreateApproval 创建 HITL 人工审批记录。
func (r *Repo) CreateApproval(ctx context.Context, approval *domainagent.Approval) error {
	if approval == nil || strings.TrimSpace(approval.ApprovalID) == "" || strings.TrimSpace(approval.RunID) == "" || approval.UserID == 0 {
		return repository.ErrInvalidInput
	}
	status := strings.TrimSpace(approval.Status)
	if status == "" {
		status = domainagent.ApprovalStatusPending
	}
	riskLevel := strings.TrimSpace(approval.RiskLevel)
	if riskLevel == "" {
		riskLevel = domainagent.RiskLevelHigh
	}
	argsJSON := strings.TrimSpace(approval.ArgumentsJSON)
	if argsJSON == "" {
		argsJSON = "{}"
	}
	createdAt := approval.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	record := models.AgentApproval{
		ApprovalID:     strings.TrimSpace(approval.ApprovalID),
		RunID:          strings.TrimSpace(approval.RunID),
		UserID:         approval.UserID,
		ConversationID: approval.ConversationID,
		ToolName:       strings.TrimSpace(approval.ToolName),
		ToolSource:     strings.TrimSpace(approval.ToolSource),
		RiskLevel:      riskLevel,
		Summary:        approval.Summary,
		ArgumentsJSON:  argsJSON,
		Status:         status,
		DecisionNote:   approval.DecisionNote,
		DecidedBy:      approval.DecidedBy,
		DecidedAt:      approval.DecidedAt,
		ExpiresAt:      approval.ExpiresAt,
		CreatedAt:      createdAt,
	}
	if err := r.db.WithContext(ctx).Create(&record).Error; err != nil {
		return dberror.Translate(err)
	}
	*approval = approvalToDomain(record)
	return nil
}

// GetApprovalByID 按用户和审批 ID 查询审批记录，防止跨租户越权访问。
func (r *Repo) GetApprovalByID(ctx context.Context, userID uint, approvalID string) (*domainagent.Approval, error) {
	approvalID = strings.TrimSpace(approvalID)
	if userID == 0 || approvalID == "" {
		return nil, repository.ErrInvalidInput
	}
	var record models.AgentApproval
	if err := r.db.WithContext(ctx).
		Where("approval_id = ? AND user_id = ?", approvalID, userID).
		First(&record).Error; err != nil {
		return nil, dberror.Translate(err)
	}
	result := approvalToDomain(record)
	return &result, nil
}

// ListApprovals 分页查询用户的 HITL 审批记录。
func (r *Repo) ListApprovals(ctx context.Context, filter repository.AgentApprovalListFilter, offset int, limit int) ([]domainagent.Approval, int64, error) {
	if filter.UserID == 0 {
		return nil, 0, repository.ErrInvalidInput
	}
	if limit <= 0 {
		limit = pagination.DefaultPageSize
	}
	if limit > pagination.MaxPageSize {
		limit = pagination.MaxPageSize
	}
	if offset < 0 {
		offset = 0
	}

	query := r.db.WithContext(ctx).Model(&models.AgentApproval{}).Where("user_id = ?", filter.UserID)
	if runID := strings.TrimSpace(filter.RunID); runID != "" {
		query = query.Where("run_id = ?", runID)
	}
	if filter.ConversationID != nil {
		query = query.Where("conversation_id = ?", *filter.ConversationID)
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		query = query.Where("status = ?", status)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, dberror.Translate(err)
	}

	items := make([]models.AgentApproval, 0)
	if err := query.Order("created_at DESC, id DESC").Offset(offset).Limit(limit).Find(&items).Error; err != nil {
		return nil, 0, dberror.Translate(err)
	}
	results := make([]domainagent.Approval, 0, len(items))
	for _, item := range items {
		results = append(results, approvalToDomain(item))
	}
	return results, total, nil
}

// ResolveApproval 原子地将处于 pending 状态的审批更新为 approved/rejected。
// 若审批已处于终态则返回 (current, false, nil)；若不存在则返回 repository.ErrNotFound。
func (r *Repo) ResolveApproval(
	ctx context.Context,
	userID uint,
	approvalID string,
	status string,
	note string,
	decidedBy uint,
	decidedAt time.Time,
) (*domainagent.Approval, bool, error) {
	approvalID = strings.TrimSpace(approvalID)
	status = strings.TrimSpace(status)
	if userID == 0 || approvalID == "" || (status != domainagent.ApprovalStatusApproved && status != domainagent.ApprovalStatusRejected) {
		return nil, false, repository.ErrInvalidInput
	}
	if decidedAt.IsZero() {
		decidedAt = time.Now().UTC()
	}

	var result domainagent.Approval
	resolvedNow := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 若该待审批记录已超过 expires_at，先收敛为 expired，绝不允许过期审批被批准。
		if expireErr := tx.Model(&models.AgentApproval{}).
			Where("approval_id = ? AND user_id = ? AND status = ? AND expires_at IS NOT NULL AND expires_at <= ?",
				approvalID, userID, domainagent.ApprovalStatusPending, decidedAt).
			Updates(map[string]any{
				"status":     domainagent.ApprovalStatusExpired,
				"decided_at": decidedAt,
			}).Error; expireErr != nil {
			return dberror.Translate(expireErr)
		}

		updateRes := tx.Model(&models.AgentApproval{}).
			Where("approval_id = ? AND user_id = ? AND status = ? AND (expires_at IS NULL OR expires_at > ?)",
				approvalID, userID, domainagent.ApprovalStatusPending, decidedAt).
			Updates(map[string]any{
				"status":        status,
				"decision_note": strings.TrimSpace(note),
				"decided_by":    decidedBy,
				"decided_at":    decidedAt,
			})
		if updateRes.Error != nil {
			return dberror.Translate(updateRes.Error)
		}
		resolvedNow = updateRes.RowsAffected > 0

		var record models.AgentApproval
		if err := tx.Where("approval_id = ? AND user_id = ?", approvalID, userID).First(&record).Error; err != nil {
			return dberror.Translate(err)
		}
		result = approvalToDomain(record)
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return &result, resolvedNow, nil
}

// ExpirePendingApproval 原子地将超时的 pending 审批标记为 expired。
func (r *Repo) ExpirePendingApproval(ctx context.Context, approvalID string, now time.Time) (bool, error) {
	approvalID = strings.TrimSpace(approvalID)
	if approvalID == "" {
		return false, repository.ErrInvalidInput
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res := r.db.WithContext(ctx).Model(&models.AgentApproval{}).
		Where("approval_id = ? AND status = ?", approvalID, domainagent.ApprovalStatusPending).
		Updates(map[string]any{
			"status":     domainagent.ApprovalStatusExpired,
			"decided_at": now,
		})
	if res.Error != nil {
		return false, dberror.Translate(res.Error)
	}
	return res.RowsAffected > 0, nil
}

func runToDomain(record models.AgentRun) domainagent.Run {
	return domainagent.Run{
		ID:             record.ID,
		RunID:          record.RunID,
		UserID:         record.UserID,
		ConversationID: record.ConversationID,
		Status:         record.Status,
		ModelName:      record.ModelName,
		Prompt:         record.Prompt,
		FinalOutput:    record.FinalOutput,
		StepCount:      record.StepCount,
		MaxSteps:       record.MaxSteps,
		ErrorMessage:   record.ErrorMessage,
		StartedAt:      record.StartedAt,
		CompletedAt:    record.CompletedAt,
		CreatedAt:      record.CreatedAt,
		UpdatedAt:      record.UpdatedAt,
	}
}

func eventToDomain(record models.AgentTrajectoryEvent) domainagent.TrajectoryEvent {
	return domainagent.TrajectoryEvent{
		ID:          record.ID,
		RunID:       record.RunID,
		Seq:         record.Seq,
		EventType:   record.EventType,
		PayloadJSON: record.PayloadJSON,
		CreatedAt:   record.CreatedAt,
	}
}

func approvalToDomain(record models.AgentApproval) domainagent.Approval {
	return domainagent.Approval{
		ID:             record.ID,
		ApprovalID:     record.ApprovalID,
		RunID:          record.RunID,
		UserID:         record.UserID,
		ConversationID: record.ConversationID,
		ToolName:       record.ToolName,
		ToolSource:     record.ToolSource,
		RiskLevel:      record.RiskLevel,
		Summary:        record.Summary,
		ArgumentsJSON:  record.ArgumentsJSON,
		Status:         record.Status,
		DecisionNote:   record.DecisionNote,
		DecidedBy:      record.DecidedBy,
		DecidedAt:      record.DecidedAt,
		ExpiresAt:      record.ExpiresAt,
		CreatedAt:      record.CreatedAt,
	}
}
