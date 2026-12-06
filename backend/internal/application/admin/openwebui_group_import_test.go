package admin

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"

	domainchannel "github.com/lieyanc/FireCortex/backend/internal/domain/channel"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

type openWebUIImportUserServiceStub struct {
	*adminUserServiceFake
	nextID uint
}

func newOpenWebUIImportUserServiceStub(users map[uint]domainuser.User) *openWebUIImportUserServiceStub {
	maxID := uint(0)
	for id := range users {
		if id > maxID {
			maxID = id
		}
	}
	return &openWebUIImportUserServiceStub{
		adminUserServiceFake: newAdminUserServiceFake(users),
		nextID:               maxID + 1,
	}
}

func (s *openWebUIImportUserServiceStub) ListUsersByLowerEmails(_ context.Context, emails []string) (map[string]domainuser.User, error) {
	wanted := make(map[string]struct{}, len(emails))
	for _, email := range emails {
		wanted[strings.ToLower(strings.TrimSpace(email))] = struct{}{}
	}
	out := make(map[string]domainuser.User)
	for _, item := range s.users {
		lower := strings.ToLower(strings.TrimSpace(item.Email))
		if _, ok := wanted[lower]; ok && lower != "" {
			out[lower] = item
		}
	}
	return out, nil
}

func (s *openWebUIImportUserServiceStub) ImportUsersWithCredentialsAndBalances(_ context.Context, records []repository.UserImportRecord) ([]domainuser.User, error) {
	created := make([]domainuser.User, 0, len(records))
	for _, record := range records {
		item := record.User
		item.ID = s.nextID
		s.nextID++
		s.users[item.ID] = item
		created = append(created, item)
	}
	return created, nil
}

type openWebUIGroupLoaderStub struct {
	groups []repository.OpenWebUIGroupRow
	err    error
}

func (s openWebUIGroupLoaderStub) LoadOpenWebUIGroups(context.Context, string) ([]repository.OpenWebUIGroupRow, error) {
	return s.groups, s.err
}

type statefulPermissionGroupRepoFake struct {
	nextID      uint
	groups      map[uint]domainchannel.PermissionGroup
	usersByID   map[uint][]uint
	setCalls    int
	createCalls int
}

func newStatefulPermissionGroupRepoFake(initial []domainchannel.PermissionGroup, members map[uint][]uint) *statefulPermissionGroupRepoFake {
	repo := &statefulPermissionGroupRepoFake{
		nextID:    1,
		groups:    make(map[uint]domainchannel.PermissionGroup, len(initial)),
		usersByID: make(map[uint][]uint, len(members)),
	}
	for _, g := range initial {
		repo.groups[g.ID] = g
		if g.ID >= repo.nextID {
			repo.nextID = g.ID + 1
		}
	}
	for gid, ids := range members {
		copied := append([]uint(nil), ids...)
		sort.Slice(copied, func(i, j int) bool { return copied[i] < copied[j] })
		repo.usersByID[gid] = copied
	}
	return repo
}

func (f *statefulPermissionGroupRepoFake) ListPermissionGroups(context.Context) ([]domainchannel.PermissionGroup, error) {
	out := make([]domainchannel.PermissionGroup, 0, len(f.groups))
	for _, item := range f.groups {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (f *statefulPermissionGroupRepoFake) GetPermissionGroup(_ context.Context, id uint) (*domainchannel.PermissionGroup, error) {
	item, ok := f.groups[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return &item, nil
}

func (f *statefulPermissionGroupRepoFake) CreatePermissionGroup(_ context.Context, item *domainchannel.PermissionGroup) error {
	f.createCalls++
	created := *item
	created.ID = f.nextID
	f.nextID++
	if created.RateMultiplierPercent <= 0 {
		created.RateMultiplierPercent = 100
	}
	f.groups[created.ID] = created
	*item = created
	return nil
}

func (f *statefulPermissionGroupRepoFake) UpdatePermissionGroup(context.Context, uint, string, string, int) (*domainchannel.PermissionGroup, error) {
	return nil, nil
}

func (f *statefulPermissionGroupRepoFake) DeletePermissionGroup(context.Context, uint) error {
	return nil
}

func (f *statefulPermissionGroupRepoFake) GetPermissionGroupDeleteSummary(context.Context, uint) (domainchannel.PermissionGroupDeleteSummary, error) {
	return domainchannel.PermissionGroupDeleteSummary{}, nil
}

func (f *statefulPermissionGroupRepoFake) ListGroupModelIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *statefulPermissionGroupRepoFake) ListGroupModelRules(context.Context, uint) ([]domainchannel.PermissionGroupModelRule, error) {
	return nil, nil
}

func (f *statefulPermissionGroupRepoFake) SetGroupModelAccess(context.Context, uint, []uint, []domainchannel.PermissionGroupModelRule) error {
	return nil
}

func (f *statefulPermissionGroupRepoFake) ListModelManualGroupIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *statefulPermissionGroupRepoFake) ListModelRuleGroupIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *statefulPermissionGroupRepoFake) ListModelGroupIDs(context.Context, uint) ([]uint, error) {
	return nil, nil
}

func (f *statefulPermissionGroupRepoFake) SetModelManualGroups(context.Context, uint, []uint) error {
	return nil
}

func (f *statefulPermissionGroupRepoFake) ListGroupUserIDs(_ context.Context, groupID uint) ([]uint, error) {
	return append([]uint(nil), f.usersByID[groupID]...), nil
}

func (f *statefulPermissionGroupRepoFake) SetGroupUsers(_ context.Context, groupID uint, userIDs []uint) error {
	f.setCalls++
	copied := append([]uint(nil), userIDs...)
	sort.Slice(copied, func(i, j int) bool { return copied[i] < copied[j] })
	f.usersByID[groupID] = copied
	return nil
}

func (f *statefulPermissionGroupRepoFake) findNonDefaultByName(name string) (domainchannel.PermissionGroup, bool) {
	for _, g := range f.groups {
		if !g.IsDefault && strings.EqualFold(g.Name, name) {
			return g, true
		}
	}
	return domainchannel.PermissionGroup{}, false
}

func TestImportOpenWebUIUsersSyncsPermissionGroupsDryRunApplyAndIdempotent(t *testing.T) {
	t.Parallel()

	// 已有管理员(ID=1)、已有用户 alice(ID=2)、本地原生用户 native(ID=3)
	users := newOpenWebUIImportUserServiceStub(map[uint]domainuser.User{
		1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
		2: {ID: 2, Username: "alice", Email: "alice@example.com", Role: domainuser.RoleUser},
		3: {ID: 3, Username: "native", Email: "native@example.com", Role: domainuser.RoleUser},
	})
	groupRepo := newStatefulPermissionGroupRepoFake(
		[]domainchannel.PermissionGroup{
			{ID: 1, Name: "Default", Description: "Built-in default", IsDefault: true, RateMultiplierPercent: 100},
			{ID: 2, Name: "VIP", Description: "Existing VIP", IsDefault: false, RateMultiplierPercent: 80},
		},
		map[uint][]uint{
			// native(ID=3) 和 alice(ID=2) 已经在 VIP 组内，增量合并必须保留 native 且不重复计数 alice。
			2: {2, 3},
		},
	)

	service := NewService(users, auditServiceFake{})
	service.SetPermissionGroupRepo(groupRepo)
	service.SetOpenWebUIRowLoader(openWebUIRowLoaderFake{
		rows: []repository.OpenWebUIUserRow{
			{PublicID: "ow_alice", Username: "ow_alice", DisplayName: "Alice", Email: "ALICE@example.com", Balance: 5},
			{PublicID: "ow_bob", Username: "ow_bob", DisplayName: "Bob", Email: "bob@example.com", Balance: 10},
			{PublicID: "ow_bob_dup", Username: "ow_bob_dup", DisplayName: "Bob Dup", Email: "bob@example.com", Balance: 2},
		},
	})
	service.SetOpenWebUIGroupLoader(openWebUIGroupLoaderStub{
		groups: []repository.OpenWebUIGroupRow{
			// 匹配已有非默认权限组 VIP（忽略大小写），alice 已在组内，bob 新增，orphan 不存在应跳过。
			{SourceGroupID: "g1", Name: "vip", Description: "From OpenWebUI", MemberUserIDs: []string{"ow_alice", "ow_bob", "ow_bob_dup", "ow_orphan"}},
			// 新建权限组 Engineering（同名分组自动合并成员），同时包含已有用户 alice 与新导入用户 bob。
			{SourceGroupID: "g2", Name: "Engineering", Description: "", MemberUserIDs: []string{"ow_alice"}},
			{SourceGroupID: "g3", Name: "engineering", Description: "Eng team", MemberUserIDs: []string{"ow_bob"}},
			// 同名 "Default" 不应映射到内置 IsDefault=true 组，应创建独立的可控非默认权限组。
			{SourceGroupID: "g4", Name: "Default", Description: "OpenWebUI Default", MemberUserIDs: []string{"ow_bob"}},
			// 空分组也应同步创建。
			{SourceGroupID: "g5", Name: "EmptyGroup", Description: "No members", MemberUserIDs: nil},
			// 空名称应忽略。
			{SourceGroupID: "g6", Name: "   ", Description: "Ignored", MemberUserIDs: []string{"ow_alice"}},
		},
	})

	// 1. DryRun 预览：不写入任何用户或权限组，但计数必须与实际导入完全一致。
	preview, err := service.ImportOpenWebUIUsers(
		context.Background(),
		"req_preview",
		1,
		OpenWebUIImportInput{DSN: "postgres://localhost/owui", CreditMultiplier: 1, DryRun: true},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("dryRun ImportOpenWebUIUsers error = %v", err)
	}
	if preview.Imported != 1 || preview.SkippedExistingEmail != 1 || preview.SkippedDuplicateSourceEmail != 1 {
		t.Fatalf("unexpected preview user counts: %+v", preview)
	}
	// GroupsScanned=6; VIP matched (+1 bob), Engineering created (+2 alice,bob), Default created (+1 bob), EmptyGroup created (+0) => total +4 memberships.
	if preview.GroupsScanned != 6 || preview.GroupsCreated != 3 || preview.GroupsMatched != 1 || preview.GroupMembersAdded != 4 {
		t.Fatalf("unexpected preview group counts: %+v", preview)
	}
	if groupRepo.createCalls != 0 || groupRepo.setCalls != 0 {
		t.Fatalf("dryRun must not mutate permission groups, got create=%d set=%d", groupRepo.createCalls, groupRepo.setCalls)
	}

	// 2. 真实导入：结果必须与 DryRun 预览完全一致。
	applied, err := service.ImportOpenWebUIUsers(
		context.Background(),
		"req_apply",
		1,
		OpenWebUIImportInput{DSN: "postgres://localhost/owui", CreditMultiplier: 1, DryRun: false},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("apply ImportOpenWebUIUsers error = %v", err)
	}
	if applied.Imported != preview.Imported ||
		applied.SkippedExistingEmail != preview.SkippedExistingEmail ||
		applied.GroupsScanned != preview.GroupsScanned ||
		applied.GroupsCreated != preview.GroupsCreated ||
		applied.GroupsMatched != preview.GroupsMatched ||
		applied.GroupMembersAdded != preview.GroupMembersAdded {
		t.Fatalf("apply counts mismatch preview: apply=%+v preview=%+v", applied, preview)
	}

	// 验证 VIP 保留原生用户 3、已有用户 2，并新增 bob(ID=4)。
	if !slices.Equal(groupRepo.usersByID[2], []uint{2, 3, 4}) {
		t.Fatalf("expected VIP members [2 3 4], got %#v", groupRepo.usersByID[2])
	}
	// 验证内置默认组(ID=1) 未被修改。
	if len(groupRepo.usersByID[1]) != 0 {
		t.Fatalf("built-in default group must remain untouched, got %#v", groupRepo.usersByID[1])
	}
	// 验证新建权限组 Engineering 合并描述与成员 [2, 4]。
	engGroup, ok := groupRepo.findNonDefaultByName("Engineering")
	if !ok {
		t.Fatalf("expected Engineering permission group to be created")
	}
	if engGroup.Description != "Eng team" || engGroup.RateMultiplierPercent != 100 {
		t.Fatalf("unexpected Engineering group metadata: %+v", engGroup)
	}
	if !slices.Equal(groupRepo.usersByID[engGroup.ID], []uint{2, 4}) {
		t.Fatalf("expected Engineering members [2 4], got %#v", groupRepo.usersByID[engGroup.ID])
	}
	// 验证新建的非默认 Default 组包含 bob(4)。
	customDefault, ok := groupRepo.findNonDefaultByName("Default")
	if !ok || customDefault.IsDefault {
		t.Fatalf("expected non-default Default permission group to be created")
	}
	if !slices.Equal(groupRepo.usersByID[customDefault.ID], []uint{4}) {
		t.Fatalf("expected custom Default members [4], got %#v", groupRepo.usersByID[customDefault.ID])
	}
	// 验证空分组 EmptyGroup 被创建且无成员。
	emptyGroup, ok := groupRepo.findNonDefaultByName("EmptyGroup")
	if !ok || len(groupRepo.usersByID[emptyGroup.ID]) != 0 {
		t.Fatalf("expected EmptyGroup created with 0 members, ok=%v members=%#v", ok, groupRepo.usersByID[emptyGroup.ID])
	}

	// 3. 再次执行导入应完全幂等：0 新用户、0 新建权限组、4 匹配权限组、0 新增成员关联、0 额外写操作。
	prevCreateCalls, prevSetCalls := groupRepo.createCalls, groupRepo.setCalls
	rerun, err := service.ImportOpenWebUIUsers(
		context.Background(),
		"req_rerun",
		1,
		OpenWebUIImportInput{DSN: "postgres://localhost/owui", CreditMultiplier: 1, DryRun: false},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("rerun ImportOpenWebUIUsers error = %v", err)
	}
	if rerun.Imported != 0 || rerun.GroupsCreated != 0 || rerun.GroupsMatched != 4 || rerun.GroupMembersAdded != 0 {
		t.Fatalf("expected idempotent rerun counts, got %+v", rerun)
	}
	if groupRepo.createCalls != prevCreateCalls || groupRepo.setCalls != prevSetCalls {
		t.Fatalf("idempotent rerun must not write to permission groups")
	}
}

func TestImportOpenWebUIUsersSyncsGroupsEvenWhenSourceUsersEmpty(t *testing.T) {
	t.Parallel()

	users := newOpenWebUIImportUserServiceStub(map[uint]domainuser.User{
		1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
	})
	groupRepo := newStatefulPermissionGroupRepoFake(nil, nil)

	service := NewService(users, auditServiceFake{})
	service.SetPermissionGroupRepo(groupRepo)
	service.SetOpenWebUIRowLoader(openWebUIRowLoaderFake{rows: nil})
	service.SetOpenWebUIGroupLoader(openWebUIGroupLoaderStub{
		groups: []repository.OpenWebUIGroupRow{
			{SourceGroupID: "g1", Name: "Beta", Description: "Beta testers"},
		},
	})

	result, err := service.ImportOpenWebUIUsers(
		context.Background(),
		"req_empty_users",
		1,
		OpenWebUIImportInput{DSN: "postgres://localhost/owui", CreditMultiplier: 1, DryRun: false},
		"127.0.0.1",
		"test",
	)
	if err != nil {
		t.Fatalf("ImportOpenWebUIUsers error = %v", err)
	}
	if result.Scanned != 0 || result.GroupsScanned != 1 || result.GroupsCreated != 1 || result.GroupMembersAdded != 0 {
		t.Fatalf("unexpected result when only groups exist: %+v", result)
	}
}

func TestImportOpenWebUIUsersRequiresPermissionGroupRepoWhenGroupsExist(t *testing.T) {
	t.Parallel()

	users := newOpenWebUIImportUserServiceStub(map[uint]domainuser.User{
		1: {ID: 1, Username: "admin", Email: "admin@example.com", Role: domainuser.RoleSuperAdmin},
	})
	service := NewService(users, auditServiceFake{})
	service.SetOpenWebUIRowLoader(openWebUIRowLoaderFake{rows: nil})
	service.SetOpenWebUIGroupLoader(openWebUIGroupLoaderStub{
		groups: []repository.OpenWebUIGroupRow{
			{SourceGroupID: "g1", Name: "Beta"},
		},
	})

	_, err := service.ImportOpenWebUIUsers(
		context.Background(),
		"req_missing_group_repo",
		1,
		OpenWebUIImportInput{DSN: "postgres://localhost/owui", CreditMultiplier: 1, DryRun: true},
		"127.0.0.1",
		"test",
	)
	if !errors.Is(err, ErrOpenWebUIImportFailed) {
		t.Fatalf("expected ErrOpenWebUIImportFailed when permissionGroupRepo is nil, got %v", err)
	}
}
