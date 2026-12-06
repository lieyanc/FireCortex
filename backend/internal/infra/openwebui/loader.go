package openwebui

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/lieyanc/FireCortex/backend/internal/repository"
	"gorm.io/gorm"
)

// RowLoader 从外部 OpenWebUI 数据库读取用户、分组、对话、LLM 与工作区数据。
type RowLoader struct{}

// NewRowLoader 创建 OpenWebUI 行加载器。
func NewRowLoader() RowLoader {
	return RowLoader{}
}

type userRow struct {
	PublicID        string  `gorm:"column:public_id"`
	Username        string  `gorm:"column:username"`
	DisplayName     string  `gorm:"column:display_name"`
	Email           string  `gorm:"column:email"`
	Balance         float64 `gorm:"column:balance"`
	Role            string  `gorm:"column:role"`
	ProfileImageURL string  `gorm:"column:profile_image_url"`
	SettingsJSON    string  `gorm:"column:settings_json"`
	PasswordHash    string  `gorm:"column:password_hash"`
	AuthActiveRaw   string  `gorm:"column:auth_active_raw"`
	CreatedAtRaw    string  `gorm:"column:created_at_raw"`
	LastActiveAtRaw string  `gorm:"column:last_active_at_raw"`
}

type userQueryOptions struct {
	HasCredit       bool
	HasRole         bool
	HasProfileImage bool
	HasSettings     bool
	HasCreatedAt    bool
	HasLastActiveAt bool
	HasAuth         bool
	HasAuthPassword bool
	HasAuthActive   bool
}

// LoadOpenWebUIRows 仅在单次导入期间打开外部数据库，读取用户、余额与扩展资料/凭据字段。
func (RowLoader) LoadOpenWebUIRows(ctx context.Context, dsn string) ([]repository.OpenWebUIUserRow, error) {
	db, err := openDB(dsn)
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()

	migrator := db.Migrator()
	opts := inspectUserQueryOptions(migrator)
	rows := make([]userRow, 0)
	query := buildUserImportQuery(opts)
	if err = db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return nil, err
	}

	results := make([]repository.OpenWebUIUserRow, 0, len(rows))
	for _, row := range rows {
		results = append(results, repository.OpenWebUIUserRow{
			PublicID:        row.PublicID,
			Username:        row.Username,
			DisplayName:     row.DisplayName,
			Email:           row.Email,
			Balance:         row.Balance,
			Role:            strings.TrimSpace(row.Role),
			ProfileImageURL: strings.TrimSpace(row.ProfileImageURL),
			SettingsJSON:    row.SettingsJSON,
			PasswordHash:    strings.TrimSpace(row.PasswordHash),
			AuthActive:      parseOptionalSQLBool(row.AuthActiveRaw),
			CreatedAtRaw:    strings.TrimSpace(row.CreatedAtRaw),
			LastActiveAtRaw: strings.TrimSpace(row.LastActiveAtRaw),
		})
	}
	return results, nil
}

func inspectUserQueryOptions(migrator gorm.Migrator) userQueryOptions {
	hasAuth := migrator.HasTable("auth") && migrator.HasColumn("auth", "id")
	return userQueryOptions{
		HasCredit:       migrator.HasTable("credit") && migrator.HasColumn("credit", "user_id") && migrator.HasColumn("credit", "credit"),
		HasRole:         migrator.HasColumn("user", "role"),
		HasProfileImage: migrator.HasColumn("user", "profile_image_url"),
		HasSettings:     migrator.HasColumn("user", "settings"),
		HasCreatedAt:    migrator.HasColumn("user", "created_at"),
		HasLastActiveAt: migrator.HasColumn("user", "last_active_at"),
		HasAuth:         hasAuth,
		HasAuthPassword: hasAuth && migrator.HasColumn("auth", "password"),
		HasAuthActive:   hasAuth && migrator.HasColumn("auth", "active"),
	}
}

func buildUserImportQuery(opts userQueryOptions) string {
	balanceExpr := `0`
	creditJoin := ""
	if opts.HasCredit {
		balanceExpr = `COALESCE(c.credit, 0)`
		creditJoin = ` LEFT JOIN "credit" AS c ON u.id = c.user_id`
	}
	roleExpr := `''`
	if opts.HasRole {
		roleExpr = `COALESCE(CAST(u.role AS TEXT), '')`
	}
	avatarExpr := `''`
	if opts.HasProfileImage {
		avatarExpr = `COALESCE(CAST(u.profile_image_url AS TEXT), '')`
	}
	settingsExpr := `''`
	if opts.HasSettings {
		settingsExpr = `COALESCE(CAST(u.settings AS TEXT), '')`
	}
	createdExpr := `''`
	if opts.HasCreatedAt {
		createdExpr = `COALESCE(CAST(u.created_at AS TEXT), '')`
	}
	lastActiveExpr := `''`
	if opts.HasLastActiveAt {
		lastActiveExpr = `COALESCE(CAST(u.last_active_at AS TEXT), '')`
	}
	passwordExpr := `''`
	authActiveExpr := `''`
	authJoin := ""
	if opts.HasAuth {
		authJoin = ` LEFT JOIN "auth" AS a ON u.id = a.id`
		if opts.HasAuthPassword {
			passwordExpr = `COALESCE(CAST(a.password AS TEXT), '')`
		}
		if opts.HasAuthActive {
			authActiveExpr = `COALESCE(CAST(a.active AS TEXT), '')`
		}
	}
	return fmt.Sprintf(`SELECT u.id AS "public_id",
       u.id AS "username",
       u.name AS "display_name",
       u.email AS "email",
       %s AS "balance",
       %s AS "role",
       %s AS "profile_image_url",
       %s AS "settings_json",
       %s AS "password_hash",
       %s AS "auth_active_raw",
       %s AS "created_at_raw",
       %s AS "last_active_at_raw"
FROM "user" AS u%s%s`,
		balanceExpr,
		roleExpr,
		avatarExpr,
		settingsExpr,
		passwordExpr,
		authActiveExpr,
		createdExpr,
		lastActiveExpr,
		creditJoin,
		authJoin,
	)
}

func parseOptionalSQLBool(raw string) *bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "t", "yes":
		v := true
		return &v
	case "0", "false", "f", "no":
		v := false
		return &v
	default:
		return nil
	}
}

func openDB(dsn string) (*gorm.DB, error) {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		return nil, repository.ErrInvalidInput
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		if _, err := url.Parse(trimmed); err != nil {
			return nil, repository.ErrInvalidInput
		}
		return openPostgres(trimmed)
	}
	const sqliteScheme = "sqlite://"
	if strings.HasPrefix(lower, sqliteScheme) {
		trimmed = trimmed[len(sqliteScheme):]
		if strings.TrimSpace(trimmed) == "" {
			return nil, repository.ErrInvalidInput
		}
	}
	return openSQLite(trimmed)
}
