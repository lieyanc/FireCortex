package repository

// OpenWebUIGroupRow 描述从外部 OpenWebUI 数据库读取的用户分组及其成员源用户 ID。
type OpenWebUIGroupRow struct {
	SourceGroupID string
	Name          string
	Description   string
	MemberUserIDs []string
}
