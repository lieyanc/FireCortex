package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	auditapp "github.com/lieyanc/FireCortex/backend/internal/application/audit"
	apppersonalprovider "github.com/lieyanc/FireCortex/backend/internal/application/personalprovider"
	appupload "github.com/lieyanc/FireCortex/backend/internal/application/upload"
	userapp "github.com/lieyanc/FireCortex/backend/internal/application/user"
	domainuser "github.com/lieyanc/FireCortex/backend/internal/domain/user"
	"github.com/lieyanc/FireCortex/backend/internal/pkg/textutil"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"golang.org/x/crypto/bcrypt"
)

const (
	openWebUIImportSource             = "openwebui"
	openWebUIImportDedupeField        = "email"
	openWebUIImportDedupeRule         = "Existing users are matched by email and skipped without modification; OpenWebUI user groups, preferences, and direct connections are merged without overwriting."
	openWebUIAppearanceDefaults       = `{"chatFont":"default","chatFontWeight":"regular","fontSize":"standard","preset":"default","theme":"system"}`
	openWebUIPasswordHashCost         = 12
	openWebUIMaxProfilePreferencesLen = 1024
)

type openWebUIImportCandidate struct {
	sourceKey             string
	email                 string
	lowerEmail            string
	displayName           string
	role                  string
	status                string
	avatarURL             string
	avatarDataURI         string
	profilePreferences    string
	appearancePreferences string
	passwordHash          string
	passwordPreserved     bool
	createdAt             time.Time
	lastLoginAt           *time.Time
	balanceNanousd        int64
	userSettingsPatch     map[string]string
	directConnections     []apppersonalprovider.OpenWebUIProviderImportInput
}

type openWebUIImportUserService interface {
	ListUsersByLowerEmails(ctx context.Context, emails []string) (map[string]domainuser.User, error)
	ListAllUsernames(ctx context.Context) ([]string, error)
	ImportUsersWithCredentialsAndBalances(ctx context.Context, records []repository.UserImportRecord) ([]domainuser.User, error)
}

type openWebUIRowLoader interface {
	LoadOpenWebUIRows(ctx context.Context, dsn string) ([]repository.OpenWebUIUserRow, error)
}

type openWebUIUserSettingsService interface {
	PatchSettings(ctx context.Context, userID uint, patches map[string]string) (map[string]string, error)
}

type openWebUIPersonalProviderImporter interface {
	ImportOpenWebUIProvider(
		ctx context.Context,
		ownerUserID uint,
		input apppersonalprovider.OpenWebUIProviderImportInput,
		dryRun bool,
	) (apppersonalprovider.OpenWebUIProviderImportOutcome, error)
}

type openWebUIFileUploader interface {
	UploadFile(ctx context.Context, input appupload.UploadFileInput) (*appupload.UploadFileResult, error)
}

// ImportOpenWebUIUsers 从 OpenWebUI 数据库导入用户。
func (s *Service) ImportOpenWebUIUsers(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	input OpenWebUIImportInput,
	ip string,
	userAgent string,
) (*OpenWebUIImportResult, error) {
	if _, err := s.getActorUser(ctx, actorUserID); err != nil {
		return nil, err
	}
	if !validCreditMultiplier(input.CreditMultiplier) {
		return nil, ErrInvalidImportMultiplier
	}
	importUserService, ok := s.userService.(openWebUIImportUserService)
	if !ok {
		return nil, ErrOpenWebUIImportFailed
	}
	if s.openWebUIRowLoader == nil {
		return nil, ErrOpenWebUIImportFailed
	}

	rows, err := s.openWebUIRowLoader.LoadOpenWebUIRows(ctx, input.DSN)
	if err != nil {
		if errors.Is(err, repository.ErrInvalidInput) {
			return nil, ErrInvalidImportDSN
		}
		return nil, ErrOpenWebUIImportFailed
	}

	groupRows, err := s.loadOpenWebUIGroups(ctx, input.DSN)
	if err != nil {
		return nil, err
	}

	result := &OpenWebUIImportResult{
		Source:      openWebUIImportSource,
		DedupeField: openWebUIImportDedupeField,
		DedupeRule:  openWebUIImportDedupeRule,
		Scanned:     len(rows),
	}

	sourceUserEmailByID := buildOpenWebUISourceUserEmailMap(rows)
	groupCandidates := buildOpenWebUIGroupCandidates(groupRows, sourceUserEmailByID, result)
	candidates, emailKeys := s.buildOpenWebUIImportCandidates(rows, input.CreditMultiplier, result)

	existingByEmail := make(map[string]domainuser.User)
	if len(emailKeys) > 0 {
		existingByEmail, err = importUserService.ListUsersByLowerEmails(ctx, emailKeys)
		if err != nil {
			return nil, err
		}
	}

	existingUserIDByEmail := make(map[string]uint, len(existingByEmail))
	for lowerEmail, item := range existingByEmail {
		if item.ID > 0 {
			existingUserIDByEmail[lowerEmail] = item.ID
		}
	}

	if input.DryRun {
		pendingNewUserEmails := make(map[string]struct{}, len(candidates))
		for _, candidate := range candidates {
			if existingUser, exists := existingByEmail[candidate.lowerEmail]; exists {
				result.SkippedExistingEmail++
				if err = s.syncOpenWebUIPersonalProviders(ctx, existingUser.ID, candidate.directConnections, true, result); err != nil {
					return nil, err
				}
				continue
			}
			result.Imported++
			if candidate.passwordPreserved {
				result.PasswordsPreserved++
			}
			if len(candidate.userSettingsPatch) > 0 && s.userSettingsService != nil {
				result.UserSettingsImported++
			}
			if s.personalProviderImporter != nil {
				countDryRunNewUserPersonalProviders(candidate.directConnections, result)
			}
			pendingNewUserEmails[candidate.lowerEmail] = struct{}{}
		}
		if err = s.syncOpenWebUIGroups(ctx, groupCandidates, existingUserIDByEmail, pendingNewUserEmails, true, result); err != nil {
			return nil, err
		}
		return result, nil
	}

	records := make([]repository.UserImportRecord, 0, len(candidates))
	newCandidatesByEmail := make(map[string]openWebUIImportCandidate, len(candidates))
	if len(candidates) > 0 {
		usernames, listErr := importUserService.ListAllUsernames(ctx)
		if listErr != nil {
			return nil, listErr
		}
		usedUsernames := make(map[string]struct{}, len(usernames)+len(candidates))
		for _, username := range usernames {
			value := strings.ToLower(strings.TrimSpace(username))
			if value != "" {
				usedUsernames[value] = struct{}{}
			}
		}

		now := time.Now()
		for _, candidate := range candidates {
			if _, exists := existingByEmail[candidate.lowerEmail]; exists {
				result.SkippedExistingEmail++
				continue
			}

			var passwordHash string
			passwordOrigin := domainuser.PasswordOriginAdminCreated
			if candidate.passwordPreserved && candidate.passwordHash != "" {
				passwordHash = candidate.passwordHash
				passwordOrigin = domainuser.PasswordOriginLocalRegister
				result.PasswordsPreserved++
			} else {
				generatedHash, hashErr := bcrypt.GenerateFromPassword([]byte(randomImportPassword()), openWebUIPasswordHashCost)
				if hashErr != nil {
					return nil, hashErr
				}
				passwordHash = string(generatedHash)
			}
			username := resolveOpenWebUIUsername(candidate.sourceKey, candidate.lowerEmail, usedUsernames)
			userRecord := domainuser.User{
				PublicID:              resolveOpenWebUIPublicID(candidate.sourceKey, candidate.lowerEmail),
				Username:              username,
				DisplayName:           candidate.displayName,
				AvatarURL:             candidate.avatarURL,
				Email:                 candidate.email,
				EmailSource:           domainuser.EmailSourceProviderVerified,
				Role:                  candidate.role,
				Status:                candidate.status,
				Timezone:              "Asia/Shanghai",
				Locale:                "zh-CN",
				ProfilePreferences:    candidate.profilePreferences,
				AppearancePreferences: candidate.appearancePreferences,
				LastLoginAt:           candidate.lastLoginAt,
				CreatedAt:             candidate.createdAt,
			}
			records = append(records, repository.UserImportRecord{
				User: userRecord,
				Credential: domainuser.Credential{
					PasswordHash:      passwordHash,
					PasswordAlgo:      "bcrypt",
					PasswordEnabled:   true,
					PasswordUpdatedAt: &now,
					PasswordSetAt:     &now,
					PasswordOrigin:    passwordOrigin,
				},
				BillingBalanceNanousd:     candidate.balanceNanousd,
				BillingBalanceRefNo:       "openwebui_import",
				BillingBalanceDescription: "OpenWebUI import",
			})
			newCandidatesByEmail[candidate.lowerEmail] = candidate
		}
	}

	resolvedUserIDByEmail := existingUserIDByEmail
	if len(records) > 0 {
		createdUsers, importErr := importUserService.ImportUsersWithCredentialsAndBalances(ctx, records)
		if importErr != nil {
			return nil, importErr
		}
		for _, created := range createdUsers {
			lowerEmail := strings.ToLower(strings.TrimSpace(created.Email))
			if lowerEmail != "" && created.ID > 0 {
				resolvedUserIDByEmail[lowerEmail] = created.ID
			}
			if cand, ok := newCandidatesByEmail[lowerEmail]; ok && created.ID > 0 {
				if cand.avatarURL == "" && cand.avatarDataURI != "" && created.Status == domainuser.StatusActive {
					s.tryUploadOpenWebUIUserAvatar(ctx, created.ID, cand.avatarDataURI)
				}
				if len(cand.userSettingsPatch) > 0 && s.userSettingsService != nil {
					if _, patchErr := s.userSettingsService.PatchSettings(ctx, created.ID, cand.userSettingsPatch); patchErr == nil {
						result.UserSettingsImported++
					}
				}
			}
		}
	}
	result.Imported = len(records)

	for _, candidate := range candidates {
		userID := resolvedUserIDByEmail[candidate.lowerEmail]
		if userID == 0 || len(candidate.directConnections) == 0 {
			continue
		}
		if err = s.syncOpenWebUIPersonalProviders(ctx, userID, candidate.directConnections, false, result); err != nil {
			return nil, err
		}
	}

	if err = s.syncOpenWebUIGroups(ctx, groupCandidates, resolvedUserIDByEmail, nil, false, result); err != nil {
		return nil, err
	}

	s.writeOpenWebUIImportAudit(ctx, requestID, actorUserID, ip, userAgent, result)
	return result, nil
}

func (s *Service) buildOpenWebUIImportCandidates(rows []repository.OpenWebUIUserRow, multiplier float64, result *OpenWebUIImportResult) ([]openWebUIImportCandidate, []string) {
	candidates := make([]openWebUIImportCandidate, 0, len(rows))
	emailKeys := make([]string, 0, len(rows))
	seenSourceEmails := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		email, err := userapp.NormalizeEmail(row.Email)
		lowerEmail := strings.ToLower(strings.TrimSpace(email))
		if err != nil || lowerEmail == "" {
			result.SkippedInvalidEmail++
			continue
		}
		if _, exists := seenSourceEmails[lowerEmail]; exists {
			result.SkippedDuplicateSourceEmail++
			continue
		}
		seenSourceEmails[lowerEmail] = struct{}{}
		sourceKey := textutil.FirstNonEmpty(row.PublicID, row.Username, lowerEmail)
		if sourceKey == "" {
			result.SkippedInvalidRow++
			continue
		}
		role, status := resolveOpenWebUIUserRoleAndStatus(row.Role, row.AuthActive)
		avatarURL, avatarDataURI := resolveOpenWebUIUserAvatar(row.ProfileImageURL)
		passwordHash, preserved := normalizeOpenWebUIBcryptHash(row.PasswordHash)
		createdAt := parseOpenWebUITimestamp(row.CreatedAtRaw)
		var lastLoginAt *time.Time
		if ts := parseOpenWebUITimestamp(row.LastActiveAtRaw); !ts.IsZero() {
			lastLoginAt = &ts
		}
		profilePrefs, appearancePrefs, settingsPatch, directConns := parseOpenWebUIUserSettings(row.SettingsJSON)
		candidates = append(candidates, openWebUIImportCandidate{
			sourceKey:             sourceKey,
			email:                 email,
			lowerEmail:            lowerEmail,
			displayName:           userapp.NormalizeGeneratedDisplayName(row.DisplayName),
			role:                  role,
			status:                status,
			avatarURL:             avatarURL,
			avatarDataURI:         avatarDataURI,
			profilePreferences:    profilePrefs,
			appearancePreferences: appearancePrefs,
			passwordHash:          passwordHash,
			passwordPreserved:     preserved,
			createdAt:             createdAt,
			lastLoginAt:           lastLoginAt,
			balanceNanousd:        openWebUICreditToNanousd(row.Balance, multiplier),
			userSettingsPatch:     settingsPatch,
			directConnections:     directConns,
		})
		emailKeys = append(emailKeys, lowerEmail)
	}
	return candidates, emailKeys
}

func resolveOpenWebUIUserRoleAndStatus(rawRole string, authActive *bool) (string, string) {
	role := domainuser.RoleUser
	status := domainuser.StatusActive
	switch strings.ToLower(strings.TrimSpace(rawRole)) {
	case "admin":
		role = domainuser.RoleAdmin
	case "pending":
		status = domainuser.StatusPendingActivation
	}
	if authActive != nil && !*authActive {
		status = domainuser.StatusSuspended
	}
	return role, status
}

func resolveOpenWebUIUserAvatar(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "data:image/") {
		return "", trimmed
	}
	if iconURL := normalizeOpenWebUIExternalIconURL(trimmed); iconURL != "" && domainuser.IsValidAvatarURL(iconURL) {
		return iconURL, ""
	}
	return "", ""
}

func (s *Service) tryUploadOpenWebUIUserAvatar(ctx context.Context, userID uint, dataURI string) {
	if s.fileUploader == nil || userID == 0 || dataURI == "" {
		return
	}
	data, mimeType, ext, ok := decodeBase64DataURIImage(dataURI, openWebUIMaxAvatarBytes)
	if !ok {
		return
	}
	uploaded, err := s.fileUploader.UploadFile(ctx, appupload.UploadFileInput{
		UserID:       userID,
		Ownership:    appupload.FileOwnershipUser,
		Purpose:      "avatar",
		FileName:     "openwebui-avatar" + ext,
		MimeType:     mimeType,
		DeclaredSize: int64(len(data)),
		Reader:       bytes.NewReader(data),
		MaxBytes:     openWebUIMaxAvatarBytes,
	})
	if err != nil || uploaded == nil || strings.TrimSpace(uploaded.File.FileID) == "" {
		return
	}
	avatarURL := domainuser.BuildFileAvatarURL(uploaded.File.FileID)
	_, _ = s.userService.UpdateFields(ctx, userID, repository.UpdateUserFieldsInput{
		AvatarURL: &avatarURL,
	})
}

type openWebUIUserSettingsPayload struct {
	UI                *openWebUIUserUISettings        `json:"ui"`
	Models            []string                        `json:"models"`
	DirectConnections *openWebUIDirectConnectionsConf `json:"directConnections"`
}

type openWebUIUserUISettings struct {
	Theme             string                          `json:"theme"`
	System            string                          `json:"system"`
	Models            []string                        `json:"models"`
	CtrlEnterToSend   *bool                           `json:"ctrlEnterToSend"`
	WidescreenMode    *bool                           `json:"widescreenMode"`
	Title             *struct{ Auto *bool }           `json:"title"`
	DirectConnections *openWebUIDirectConnectionsConf `json:"directConnections"`
}

type openWebUIDirectConnectionsConf struct {
	OpenAIAPIBaseURLs []string                               `json:"OPENAI_API_BASE_URLS"`
	OpenAIAPIKeys     []string                               `json:"OPENAI_API_KEYS"`
	OpenAIAPIConfigs  map[string]openWebUIDirectConnSlotConf `json:"OPENAI_API_CONFIGS"`
	LegacyBaseURLs    []string                               `json:"openai_api_base_urls"`
	LegacyAPIKeys     []string                               `json:"openai_api_keys"`
	LegacyAPIConfigs  map[string]openWebUIDirectConnSlotConf `json:"openai_api_configs"`
}

type openWebUIDirectConnSlotConf struct {
	Enable   *bool    `json:"enable"`
	PrefixID string   `json:"prefix_id"`
	ModelIDs []string `json:"model_ids"`
}

func parseOpenWebUIUserSettings(raw string) (string, string, map[string]string, []apppersonalprovider.OpenWebUIProviderImportInput) {
	appearance := openWebUIAppearanceDefaults
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return "", appearance, nil, nil
	}
	var payload openWebUIUserSettingsPayload
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return "", appearance, nil, nil
	}

	var profilePrefs string
	settingsPatch := make(map[string]string)

	if payload.UI != nil {
		if sys := strings.TrimSpace(textutil.SanitizeForTextColumn(payload.UI.System)); sys != "" {
			profilePrefs = truncateRunes(sys, openWebUIMaxProfilePreferencesLen)
		}
		if theme := normalizeOpenWebUITheme(payload.UI.Theme); theme != "" && theme != "system" {
			appearance = `{"chatFont":"default","chatFontWeight":"regular","fontSize":"standard","preset":"default","theme":"` + theme + `"}`
		}
		if payload.UI.CtrlEnterToSend != nil && *payload.UI.CtrlEnterToSend {
			settingsPatch["chat.send_on_enter"] = "ctrl_enter"
		}
		if payload.UI.WidescreenMode != nil && *payload.UI.WidescreenMode {
			settingsPatch["chat.content_width"] = "wide"
		}
		if payload.UI.Title != nil && payload.UI.Title.Auto != nil {
			settingsPatch["chat.auto_generate_title"] = strconv.FormatBool(*payload.UI.Title.Auto)
		}
	}

	defaultModel := ""
	if len(payload.Models) > 0 {
		defaultModel = strings.TrimSpace(payload.Models[0])
	}
	if defaultModel == "" && payload.UI != nil && len(payload.UI.Models) > 0 {
		defaultModel = strings.TrimSpace(payload.UI.Models[0])
	}
	if defaultModel != "" && len(defaultModel) <= 128 {
		settingsPatch["chat.default_model"] = defaultModel
	}
	if len(settingsPatch) == 0 {
		settingsPatch = nil
	}

	directCfg := payload.DirectConnections
	if directCfg == nil && payload.UI != nil {
		directCfg = payload.UI.DirectConnections
	}
	directConns := parseOpenWebUIDirectConnections(directCfg)
	return profilePrefs, appearance, settingsPatch, directConns
}

func normalizeOpenWebUITheme(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case lower == "":
		return ""
	case strings.Contains(lower, "dark"):
		return "dark"
	case strings.Contains(lower, "light"):
		return "light"
	case lower == "system":
		return "system"
	default:
		return ""
	}
}

func parseOpenWebUIDirectConnections(cfg *openWebUIDirectConnectionsConf) []apppersonalprovider.OpenWebUIProviderImportInput {
	if cfg == nil {
		return nil
	}
	urls := cfg.OpenAIAPIBaseURLs
	keys := cfg.OpenAIAPIKeys
	configs := cfg.OpenAIAPIConfigs
	if len(urls) == 0 {
		urls = cfg.LegacyBaseURLs
		keys = cfg.LegacyAPIKeys
		configs = cfg.LegacyAPIConfigs
	}
	if len(urls) == 0 {
		return nil
	}
	results := make([]apppersonalprovider.OpenWebUIProviderImportInput, 0, len(urls))
	for idx, rawURL := range urls {
		baseURL := strings.TrimSpace(rawURL)
		if baseURL == "" {
			continue
		}
		apiKey := ""
		if idx < len(keys) {
			apiKey = strings.TrimSpace(keys[idx])
		}
		slot := configs[strconv.Itoa(idx)]
		if slot.PrefixID == "" && len(slot.ModelIDs) == 0 && slot.Enable == nil {
			if byURL, ok := configs[baseURL]; ok {
				slot = byURL
			}
		}
		enabled := slot.Enable == nil || *slot.Enable
		name := strings.TrimSpace(slot.PrefixID)
		results = append(results, apppersonalprovider.OpenWebUIProviderImportInput{
			Name:     name,
			BaseURL:  baseURL,
			APIKey:   apiKey,
			ModelIDs: slot.ModelIDs,
			Enabled:  enabled,
		})
	}
	return results
}

func (s *Service) syncOpenWebUIPersonalProviders(
	ctx context.Context,
	userID uint,
	connections []apppersonalprovider.OpenWebUIProviderImportInput,
	dryRun bool,
	result *OpenWebUIImportResult,
) error {
	if s.personalProviderImporter == nil || userID == 0 || len(connections) == 0 {
		return nil
	}
	for _, conn := range connections {
		outcome, err := s.personalProviderImporter.ImportOpenWebUIProvider(ctx, userID, conn, dryRun)
		if err != nil {
			return err
		}
		switch outcome {
		case apppersonalprovider.OpenWebUIProviderCreated:
			result.PersonalProvidersCreated++
		case apppersonalprovider.OpenWebUIProviderMatched:
			result.PersonalProvidersMatched++
		default:
			result.PersonalProvidersSkipped++
		}
	}
	return nil
}

func countDryRunNewUserPersonalProviders(connections []apppersonalprovider.OpenWebUIProviderImportInput, result *OpenWebUIImportResult) {
	seen := make(map[string]struct{}, len(connections))
	for _, conn := range connections {
		baseURL := strings.TrimRight(strings.TrimSpace(conn.BaseURL), "/")
		key := strings.TrimSpace(conn.APIKey)
		if !strings.HasPrefix(strings.ToLower(baseURL), "https://") || key == "" {
			result.PersonalProvidersSkipped++
			continue
		}
		lowerURL := strings.ToLower(baseURL)
		if _, dup := seen[lowerURL]; dup {
			result.PersonalProvidersMatched++
			continue
		}
		seen[lowerURL] = struct{}{}
		result.PersonalProvidersCreated++
	}
}

func validCreditMultiplier(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func openWebUICreditToNanousd(credit float64, multiplier float64) int64 {
	if credit <= 0 || multiplier <= 0 || math.IsNaN(credit) || math.IsInf(credit, 0) {
		return 0
	}
	value := credit * multiplier * 1_000_000_000
	if value <= 0 {
		return 0
	}
	const maxInt64 = int64(^uint64(0) >> 1)
	if value >= float64(maxInt64) {
		return maxInt64
	}
	return int64(math.Round(value))
}

func resolveOpenWebUIPublicID(sourceKey string, lowerEmail string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(sourceKey) + "\x00" + strings.TrimSpace(lowerEmail)))
	return "ow" + hex.EncodeToString(sum[:])[:30]
}

func resolveOpenWebUIUsername(sourceKey string, lowerEmail string, used map[string]struct{}) string {
	hash := shortOpenWebUIHash(sourceKey, lowerEmail)
	base := sanitizeOpenWebUIUsername(sourceKey)
	if _, err := userapp.NormalizeUsername(base); err != nil {
		base = "owui-" + hash[:8]
	}
	if len(base) > userapp.UsernameMaxLength {
		base = strings.Trim(base[:userapp.UsernameMaxLength], "-_")
	}
	if _, err := userapp.NormalizeUsername(base); err != nil {
		base = "owui-" + hash[:8]
	}
	if reserveUsername(base, used) {
		return base
	}

	prefix := base
	if len(prefix) > userapp.UsernameMaxLength-5 {
		prefix = strings.Trim(prefix[:userapp.UsernameMaxLength-5], "-_")
	}
	for offset := 0; offset+4 <= len(hash); offset += 4 {
		candidate := strings.Trim(prefix, "-_") + "-" + hash[offset:offset+4]
		if _, err := userapp.NormalizeUsername(candidate); err == nil && reserveUsername(candidate, used) {
			return candidate
		}
	}
	for offset := 0; offset+11 <= len(hash); offset++ {
		candidate := "owui-" + hash[offset:offset+11]
		if reserveUsername(candidate, used) {
			return candidate
		}
	}
	return "owui-" + hash[:11]
}

func sanitizeOpenWebUIUsername(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var builder strings.Builder
	lastDash := false
	for _, char := range value {
		valid := (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '_'
		if valid {
			builder.WriteRune(char)
			lastDash = false
			continue
		}
		if char == '-' || char == ' ' || char == '.' || char == ':' || char == '/' {
			if !lastDash {
				builder.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(builder.String(), "-_")
}

func reserveUsername(username string, used map[string]struct{}) bool {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return false
	}
	if _, exists := used[key]; exists {
		return false
	}
	used[key] = struct{}{}
	return true
}

func shortOpenWebUIHash(sourceKey string, lowerEmail string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(sourceKey) + "\x00" + strings.TrimSpace(lowerEmail)))
	return hex.EncodeToString(sum[:])
}

func randomImportPassword() string {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		sum := sha256.Sum256([]byte(time.Now().Format(time.RFC3339Nano)))
		return base64.RawURLEncoding.EncodeToString(sum[:])
	}
	return base64.RawURLEncoding.EncodeToString(buf[:])
}

func (s *Service) writeOpenWebUIImportAudit(
	ctx context.Context,
	requestID string,
	actorUserID uint,
	ip string,
	userAgent string,
	result *OpenWebUIImportResult,
) {
	if result == nil {
		return
	}
	s.auditService.Write(ctx, auditapp.WriteInput{
		RequestID:   requestID,
		ActorUserID: actorUserID,
		Action:      "admin_import_openwebui_users",
		Resource:    "user",
		ResourceID:  openWebUIImportSource,
		IP:          ip,
		UserAgent:   userAgent,
		Detail: map[string]any{
			"source":                         result.Source,
			"dedupe_field":                   result.DedupeField,
			"scanned":                        result.Scanned,
			"imported":                       result.Imported,
			"passwords_preserved":            result.PasswordsPreserved,
			"skipped_existing_email":         result.SkippedExistingEmail,
			"skipped_duplicate_source_email": result.SkippedDuplicateSourceEmail,
			"skipped_invalid_email":          result.SkippedInvalidEmail,
			"skipped_invalid_row":            result.SkippedInvalidRow,
			"groups_scanned":                 result.GroupsScanned,
			"groups_created":                 result.GroupsCreated,
			"groups_matched":                 result.GroupsMatched,
			"group_members_added":            result.GroupMembersAdded,
			"user_settings_imported":         result.UserSettingsImported,
			"personal_providers_created":     result.PersonalProvidersCreated,
			"personal_providers_matched":     result.PersonalProvidersMatched,
			"personal_providers_skipped":     result.PersonalProvidersSkipped,
		},
	})
}
