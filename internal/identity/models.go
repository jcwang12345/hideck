package identity

import "time"

type Role string

const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

func (r Role) Valid() bool {
	return r == RoleAdmin || r == RoleMember
}

type Permission string

type SessionClient string

const (
	SessionWeb SessionClient = "web"
	SessionApp SessionClient = "app"
)

type EnterpriseRole string

const (
	EnterpriseAdmin    EnterpriseRole = "admin"
	EnterpriseEmployee EnterpriseRole = "employee"
)

const (
	PermissionUsersRead  Permission = "users:read"
	PermissionUsersWrite Permission = "users:write"
)

// Principal is the authenticated identity propagated through API and service
// contexts. Authorization is derived from the current database user on every
// request; callers cannot supply any of these fields.
type Principal struct {
	UserID            string         `json:"user_id"`
	Username          string         `json:"username"`
	Role              Role           `json:"role"`
	SessionID         string         `json:"session_id"`
	SessionVersion    uint64         `json:"session_version"`
	Client            SessionClient  `json:"client_type"`
	TurnstileVerified bool           `json:"-"`
	EnterpriseID      string         `json:"enterprise_id,omitempty"`
	EnterpriseRole    EnterpriseRole `json:"enterprise_role,omitempty"`
}

func (p Principal) HasRole(roles ...Role) bool {
	for _, role := range roles {
		if p.Role == role {
			return true
		}
	}
	return false
}

func (p Principal) HasPermission(permission Permission) bool {
	if p.Role == RoleAdmin {
		return true
	}
	return false
}

// User is an application account. UsernameNormalized is the unique login key;
// Username remains the user-facing spelling.
type User struct {
	ID                 string         `gorm:"type:text;primaryKey" json:"id"`
	Username           string         `gorm:"type:text;not null" json:"username"`
	Nickname           string         `gorm:"not null;default:''" json:"nickname"`
	UsernameNormalized string         `gorm:"type:text;not null;uniqueIndex:idx_users_username_normalized" json:"-"`
	PasswordHash       string         `gorm:"type:text;not null" json:"-"`
	Role               Role           `gorm:"type:text;not null;index" json:"role"`
	EnterpriseID       string         `gorm:"not null;default:'';index" json:"enterprise_id"`
	EnterpriseRole     EnterpriseRole `gorm:"not null;default:''" json:"enterprise_role"`
	DepartmentID       string         `gorm:"not null;default:'';index" json:"department_id"`
	EnterpriseJoinedAt *time.Time     `json:"-"`
	CountryRouting     bool           `gorm:"not null;default:false" json:"-"`
	CanadaFromUS       bool           `gorm:"not null;default:false" json:"-"`
	NANPOnly           bool           `gorm:"column:nanp_only;not null;default:false" json:"-"`
	DisabledAt         *time.Time     `gorm:"index" json:"-"`
	SessionVersion     uint64         `gorm:"not null;default:1" json:"session_version"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
}

func (User) TableName() string { return "users" }

type WebSession struct {
	ID                string        `gorm:"type:text;primaryKey" json:"id"`
	UserID            string        `gorm:"type:text;not null;index" json:"user_id"`
	Client            SessionClient `gorm:"column:client_type;not null;default:web" json:"client_type"`
	TurnstileVerified bool          `gorm:"not null;default:false" json:"-"`
	TokenDigest       string        `gorm:"type:text;not null;uniqueIndex:idx_web_sessions_token_digest" json:"-"`
	SessionVersion    uint64        `gorm:"not null" json:"session_version"`
	ExpiresAt         time.Time     `gorm:"not null;index" json:"expires_at"`
	RevokedAt         *time.Time    `gorm:"index" json:"revoked_at,omitempty"`
	LastSeenAt        time.Time     `gorm:"not null" json:"last_seen_at"`
	CreatedAt         time.Time     `json:"created_at"`
	UpdatedAt         time.Time     `json:"updated_at"`
	User              User          `gorm:"foreignKey:UserID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" json:"-"`
}

func (WebSession) TableName() string { return "web_sessions" }

type UserView struct {
	ID             string         `json:"id"`
	Username       string         `json:"username"`
	Nickname       string         `json:"nickname"`
	Role           Role           `json:"role"`
	EnterpriseID   string         `json:"enterprise_id,omitempty"`
	EnterpriseRole EnterpriseRole `json:"enterprise_role,omitempty"`
	DepartmentID   string         `json:"department_id,omitempty"`
	Disabled       bool           `json:"disabled"`
	SessionVersion uint64         `json:"session_version"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

func ViewUser(user User) UserView {
	return UserView{
		ID:             user.ID,
		Username:       user.Username,
		Nickname:       user.Nickname,
		Role:           user.Role,
		EnterpriseID:   user.EnterpriseID,
		EnterpriseRole: user.EnterpriseRole,
		DepartmentID:   user.DepartmentID,
		Disabled:       user.DisabledAt != nil,
		SessionVersion: user.SessionVersion,
		CreatedAt:      user.CreatedAt,
		UpdatedAt:      user.UpdatedAt,
	}
}

type SessionView struct {
	ID        string        `json:"id"`
	Client    SessionClient `json:"client_type"`
	ExpiresAt time.Time     `json:"expires_at"`
	CreatedAt time.Time     `json:"created_at"`
}

func ViewSession(session WebSession) SessionView {
	return SessionView{ID: session.ID, Client: session.Client, ExpiresAt: session.ExpiresAt, CreatedAt: session.CreatedAt}
}
