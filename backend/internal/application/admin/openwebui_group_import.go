package admin

import (
	"context"
	"errors"
	"sort"
	"strings"

	userapp "github.com/lieyanc/FireCortex/backend/internal/application/user"
	domainchannel "github.com/lieyanc/FireCortex/backend/internal/domain/channel"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/textutil"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

const (
	openWebUIGroupNameMaxLength        = 128
	openWebUIGroupDescriptionMaxLength = 512
	openWebUIGroupDefaultRatePercent   = 100
)

type openWebUIGroupLoader interface {
	LoadOpenWebUIGroups(ctx context.Context, dsn string) ([]repository.OpenWebUIGroupRow, error)
}

type openWebUIGroupCandidate struct {
	name         string
	lowerName    string
	description  string
	memberEmails []string
	memberSet    map[string]struct{}
}

func (s *Service) resolveOpenWebUIGroupLoader() openWebUIGroupLoader {
	if s.openWebUIGroupLoader != nil {
		return s.openWebUIGroupLoader
	}
	if loader, ok := s.openWebUIRowLoader.(openWebUIGroupLoader); ok {
		return loader
	}
	return nil
}

func (s *Service) loadOpenWebUIGroups(ctx context.Context, dsn string) ([]repository.OpenWebUIGroupRow, error) {
	loader := s.resolveOpenWebUIGroupLoader()
	if loader == nil {
		return nil, nil
	}
	rows, err := loader.LoadOpenWebUIGroups(ctx, dsn)
	if err != nil {
		if errors.Is(err, repository.ErrInvalidInput) {
			return nil, ErrInvalidImportDSN
		}
		return nil, ErrOpenWebUIImportFailed
	}
	return rows, nil
}

func buildOpenWebUISourceUserEmailMap(rows []repository.OpenWebUIUserRow) map[string]string {
	result := make(map[string]string, len(rows))
	for _, row := range rows {
		email, err := userapp.NormalizeEmail(row.Email)
		lowerEmail := strings.ToLower(strings.TrimSpace(email))
		if err != nil || lowerEmail == "" {
			continue
		}
		if publicID := strings.TrimSpace(row.PublicID); publicID != "" {
			if _, exists := result[publicID]; !exists {
				result[publicID] = lowerEmail
			}
		}
		if username := strings.TrimSpace(row.Username); username != "" {
			if _, exists := result[username]; !exists {
				result[username] = lowerEmail
			}
		}
	}
	return result
}

func buildOpenWebUIGroupCandidates(
	rows []repository.OpenWebUIGroupRow,
	sourceUserEmailByID map[string]string,
	result *OpenWebUIImportResult,
) []openWebUIGroupCandidate {
	result.GroupsScanned = len(rows)
	if len(rows) == 0 {
		return nil
	}

	candidates := make([]openWebUIGroupCandidate, 0, len(rows))
	indexByLowerName := make(map[string]int, len(rows))
	for _, row := range rows {
		name := textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(row.Name), openWebUIGroupNameMaxLength)
		if name == "" {
			continue
		}
		description := textutil.TruncateTrimmed(textutil.SanitizeForTextColumn(row.Description), openWebUIGroupDescriptionMaxLength)
		lowerName := strings.ToLower(name)

		idx, exists := indexByLowerName[lowerName]
		if !exists {
			idx = len(candidates)
			indexByLowerName[lowerName] = idx
			candidates = append(candidates, openWebUIGroupCandidate{
				name:        name,
				lowerName:   lowerName,
				description: description,
				memberSet:   make(map[string]struct{}),
			})
		} else if candidates[idx].description == "" && description != "" {
			candidates[idx].description = description
		}

		cand := &candidates[idx]
		for _, rawUserID := range row.MemberUserIDs {
			sourceUserID := strings.TrimSpace(rawUserID)
			if sourceUserID == "" {
				continue
			}
			lowerEmail, ok := sourceUserEmailByID[sourceUserID]
			if !ok || lowerEmail == "" {
				continue
			}
			if _, seen := cand.memberSet[lowerEmail]; seen {
				continue
			}
			cand.memberSet[lowerEmail] = struct{}{}
			cand.memberEmails = append(cand.memberEmails, lowerEmail)
		}
	}
	return candidates
}

type permissionGroupLookup struct {
	exactByName map[string]domainchannel.PermissionGroup
	lowerByName map[string]domainchannel.PermissionGroup
}

func buildExistingPermissionGroupLookup(groups []domainchannel.PermissionGroup) permissionGroupLookup {
	sorted := make([]domainchannel.PermissionGroup, 0, len(groups))
	for _, item := range groups {
		// 内置默认组隐式涵盖全部用户且不允许维护手动成员列表，同步时不将 OpenWebUI 分组映射到默认组。
		if item.IsDefault {
			continue
		}
		sorted = append(sorted, item)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	lookup := permissionGroupLookup{
		exactByName: make(map[string]domainchannel.PermissionGroup, len(sorted)),
		lowerByName: make(map[string]domainchannel.PermissionGroup, len(sorted)),
	}
	for _, item := range sorted {
		trimmed := strings.TrimSpace(item.Name)
		if trimmed == "" {
			continue
		}
		if _, exists := lookup.exactByName[trimmed]; !exists {
			lookup.exactByName[trimmed] = item
		}
		lower := strings.ToLower(trimmed)
		if _, exists := lookup.lowerByName[lower]; !exists {
			lookup.lowerByName[lower] = item
		}
	}
	return lookup
}

func (l permissionGroupLookup) find(name string) (domainchannel.PermissionGroup, bool) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return domainchannel.PermissionGroup{}, false
	}
	if item, ok := l.exactByName[trimmed]; ok {
		return item, true
	}
	item, ok := l.lowerByName[strings.ToLower(trimmed)]
	return item, ok
}

func (l *permissionGroupLookup) add(item domainchannel.PermissionGroup) {
	trimmed := strings.TrimSpace(item.Name)
	if trimmed == "" {
		return
	}
	if _, exists := l.exactByName[trimmed]; !exists {
		l.exactByName[trimmed] = item
	}
	lower := strings.ToLower(trimmed)
	if _, exists := l.lowerByName[lower]; !exists {
		l.lowerByName[lower] = item
	}
}

func (s *Service) syncOpenWebUIGroups(
	ctx context.Context,
	candidates []openWebUIGroupCandidate,
	userIDByEmail map[string]uint,
	pendingNewUserEmails map[string]struct{},
	dryRun bool,
	result *OpenWebUIImportResult,
) error {
	if len(candidates) == 0 {
		return nil
	}
	if s.permissionGroupRepo == nil {
		return ErrOpenWebUIImportFailed
	}

	existingGroups, err := s.permissionGroupRepo.ListPermissionGroups(ctx)
	if err != nil {
		return err
	}
	lookup := buildExistingPermissionGroupLookup(existingGroups)

	for _, cand := range candidates {
		if existingGroup, matched := lookup.find(cand.name); matched {
			result.GroupsMatched++
			existingMemberIDs, listErr := s.permissionGroupRepo.ListGroupUserIDs(ctx, existingGroup.ID)
			if listErr != nil {
				return listErr
			}

			if dryRun {
				result.GroupMembersAdded += countDryRunGroupMembersAdded(
					cand.memberEmails,
					existingMemberIDs,
					userIDByEmail,
					pendingNewUserEmails,
				)
				continue
			}

			targetUserIDs := resolveGroupTargetUserIDs(cand.memberEmails, userIDByEmail)
			mergedIDs, addedCount := mergePermissionGroupUserIDs(existingMemberIDs, targetUserIDs)
			if addedCount > 0 {
				if err = s.permissionGroupRepo.SetGroupUsers(ctx, existingGroup.ID, mergedIDs); err != nil {
					return err
				}
				result.GroupMembersAdded += addedCount
			}
			continue
		}

		result.GroupsCreated++
		if dryRun {
			result.GroupMembersAdded += countDryRunGroupMembersAdded(
				cand.memberEmails,
				nil,
				userIDByEmail,
				pendingNewUserEmails,
			)
			continue
		}

		createdGroup := &domainchannel.PermissionGroup{
			Name:                  cand.name,
			Description:           cand.description,
			RateMultiplierPercent: openWebUIGroupDefaultRatePercent,
		}
		if err = s.permissionGroupRepo.CreatePermissionGroup(ctx, createdGroup); err != nil {
			return err
		}
		lookup.add(*createdGroup)

		targetUserIDs := resolveGroupTargetUserIDs(cand.memberEmails, userIDByEmail)
		if len(targetUserIDs) > 0 {
			if err = s.permissionGroupRepo.SetGroupUsers(ctx, createdGroup.ID, targetUserIDs); err != nil {
				return err
			}
			result.GroupMembersAdded += len(targetUserIDs)
		}
	}

	return nil
}

func countDryRunGroupMembersAdded(
	memberEmails []string,
	existingMemberIDs []uint,
	existingUserIDByEmail map[string]uint,
	pendingNewUserEmails map[string]struct{},
) int {
	if len(memberEmails) == 0 {
		return 0
	}
	existingMembers := make(map[uint]struct{}, len(existingMemberIDs))
	for _, id := range existingMemberIDs {
		if id > 0 {
			existingMembers[id] = struct{}{}
		}
	}

	added := 0
	for _, email := range memberEmails {
		if userID, exists := existingUserIDByEmail[email]; exists && userID > 0 {
			if _, alreadyMember := existingMembers[userID]; !alreadyMember {
				existingMembers[userID] = struct{}{}
				added++
			}
			continue
		}
		if _, willImport := pendingNewUserEmails[email]; willImport {
			added++
		}
	}
	return added
}

func resolveGroupTargetUserIDs(memberEmails []string, userIDByEmail map[string]uint) []uint {
	if len(memberEmails) == 0 {
		return nil
	}
	seen := make(map[uint]struct{}, len(memberEmails))
	ids := make([]uint, 0, len(memberEmails))
	for _, email := range memberEmails {
		userID := userIDByEmail[email]
		if userID == 0 {
			continue
		}
		if _, exists := seen[userID]; exists {
			continue
		}
		seen[userID] = struct{}{}
		ids = append(ids, userID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func mergePermissionGroupUserIDs(existing []uint, additions []uint) ([]uint, int) {
	seen := make(map[uint]struct{}, len(existing)+len(additions))
	merged := make([]uint, 0, len(existing)+len(additions))
	for _, id := range existing {
		if id == 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		merged = append(merged, id)
	}
	added := 0
	for _, id := range additions {
		if id == 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		merged = append(merged, id)
		added++
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i] < merged[j] })
	return merged, added
}
