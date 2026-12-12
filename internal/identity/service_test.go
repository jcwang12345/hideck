package identity

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

func newTestService(t *testing.T) (*Service, *gorm.DB, *time.Time) {
	t.Helper()
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "identity.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.November, 20, 8, 0, 0, 0, time.UTC)
	service := NewServiceWithOptions(database, Options{
		Now:        func() time.Time { return now },
		SessionTTL: time.Hour,
		BcryptCost: bcrypt.MinCost,
	})
	return service, database, &now
}

func TestEnterpriseFirstAssignmentPreservesHistoryButTransfersHaveCutoffs(t *testing.T) {
	service, _, clock := newTestService(t)
	ctx := t.Context()
	first, err := service.SaveEnterprise(ctx, "", "First company")
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.SaveEnterprise(ctx, "", "Second company")
	if err != nil {
		t.Fatal(err)
	}
	member, err := service.CreateUser(ctx, "existing-operator", "MemberPassword9!", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	step := func(enterprise string, role EnterpriseRole, expectCutoff bool) {
		t.Helper()
		*clock = clock.Add(time.Hour)
		updated, err := service.UpdateUser(ctx, member.ID, UserPatch{EnterpriseID: &enterprise, EnterpriseRole: &role})
		if err != nil {
			t.Fatal(err)
		}
		if expectCutoff {
			if updated.EnterpriseJoinedAt == nil || !updated.EnterpriseJoinedAt.Equal(*clock) {
				t.Fatalf("cutoff = %v, want %v", updated.EnterpriseJoinedAt, *clock)
			}
		} else if updated.EnterpriseJoinedAt != nil {
			t.Fatalf("first assignment discarded standalone history at %v", updated.EnterpriseJoinedAt)
		}
	}
	step(first.ID, EnterpriseEmployee, false)
	step(first.ID, EnterpriseAdmin, false)
	step(second.ID, EnterpriseEmployee, true)
	step("", "", true)
	step(first.ID, EnterpriseAdmin, true)
}

func TestBootstrapAdminHashesLegacyPasswordAndIsIdempotent(t *testing.T) {
	service, database, _ := newTestService(t)
	ctx := context.Background()
	admin, created, err := service.EnsureBootstrapAdmin(ctx, "Admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if !created || admin.Role != RoleAdmin || admin.UsernameNormalized != "admin" {
		t.Fatalf("unexpected bootstrap user: %+v created=%v", admin, created)
	}
	if admin.PasswordHash == "admin" || bcrypt.CompareHashAndPassword([]byte(admin.PasswordHash), []byte("admin")) != nil {
		t.Fatal("legacy password was not stored as a valid bcrypt digest")
	}
	second, created, err := service.EnsureBootstrapAdmin(ctx, "different", "DifferentPassword9!")
	if err != nil {
		t.Fatal(err)
	}
	if created || second.ID != admin.ID {
		t.Fatalf("bootstrap was not idempotent: first=%s second=%s created=%v", admin.ID, second.ID, created)
	}
	var count int64
	if err := database.Model(&User{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("user count=%d err=%v", count, err)
	}
}

func TestBootstrapAdminRecoversConfiguredMemberWhenNoAdminExists(t *testing.T) {
	service, database, _ := newTestService(t)
	ctx := context.Background()
	member, err := service.CreateUser(ctx, "Admin", "MemberPassword9!", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	oldSession, err := service.Login(ctx, "admin", "MemberPassword9!")
	if err != nil {
		t.Fatal(err)
	}

	recovered, bootstrapped, err := service.EnsureBootstrapAdmin(ctx, "Admin", "LegacyAdminPassword9!")
	if err != nil {
		t.Fatal(err)
	}
	if !bootstrapped || recovered.ID != member.ID || recovered.Role != RoleAdmin || recovered.DisabledAt != nil {
		t.Fatalf("recovered user=%+v bootstrapped=%v member=%+v", recovered, bootstrapped, member)
	}
	if _, _, err := service.Authenticate(ctx, oldSession.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("pre-recovery session err=%v, want unauthorized", err)
	}
	if _, err := service.Login(ctx, "admin", "MemberPassword9!"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("pre-recovery password err=%v, want invalid credentials", err)
	}
	if _, err := service.Login(ctx, "admin", "LegacyAdminPassword9!"); err != nil {
		t.Fatalf("legacy administrator password did not recover access: %v", err)
	}
	var count int64
	if err := database.Model(&User{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("user count=%d err=%v", count, err)
	}
}

func TestBootstrapAdminReturnsEnabledAdminAfterEarlierMember(t *testing.T) {
	service, _, _ := newTestService(t)
	ctx := context.Background()
	if _, err := service.CreateUser(ctx, "member-first", "MemberPassword9!", RoleMember); err != nil {
		t.Fatal(err)
	}
	admin, err := service.CreateUser(ctx, "existing-admin", "AdminPassword9!", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	got, bootstrapped, err := service.EnsureBootstrapAdmin(ctx, "legacy-admin", "LegacyPassword9!")
	if err != nil {
		t.Fatal(err)
	}
	if bootstrapped || got.ID != admin.ID || got.Role != RoleAdmin {
		t.Fatalf("bootstrap selected user=%+v bootstrapped=%v, want admin=%+v", got, bootstrapped, admin)
	}
}

func TestOpaqueSessionStoresOnlyDigestAndExpires(t *testing.T) {
	service, database, now := newTestService(t)
	ctx := context.Background()
	if _, _, err := service.EnsureBootstrapAdmin(ctx, "admin", "CorrectHorse9!"); err != nil {
		t.Fatal(err)
	}
	result, err := service.Login(ctx, "ADMIN", "CorrectHorse9!")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result.Token, "hd1_") || result.Session.TokenDigest == result.Token || strings.Contains(result.Session.TokenDigest, result.Token) {
		t.Fatalf("token was not opaque/digested: token=%q digest=%q", result.Token, result.Session.TokenDigest)
	}
	var persisted WebSession
	if err := database.First(&persisted, "id = ?", result.Session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.TokenDigest != tokenDigest(result.Token) {
		t.Fatal("persisted token digest does not match")
	}
	principal, _, err := service.Authenticate(ctx, result.Token)
	if err != nil || principal.UserID != result.User.ID || principal.SessionID != result.Session.ID {
		t.Fatalf("authenticate principal=%+v err=%v", principal, err)
	}
	*now = now.Add(time.Hour)
	if _, _, err := service.Authenticate(ctx, result.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired session err=%v want unauthorized", err)
	}
}

func TestSessionVersionRevokesExistingSessions(t *testing.T) {
	service, _, _ := newTestService(t)
	ctx := context.Background()
	if _, _, err := service.EnsureBootstrapAdmin(ctx, "admin", "CorrectHorse9!"); err != nil {
		t.Fatal(err)
	}
	member, err := service.CreateUser(ctx, "Member", "MemberPassword9!", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	login, err := service.Login(ctx, "member", "MemberPassword9!")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RevokeUserSessions(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Authenticate(ctx, login.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked session err=%v want unauthorized", err)
	}
	login, err = service.Login(ctx, "member", "MemberPassword9!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ResetPassword(ctx, member.ID, "ReplacementPassword9!"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Authenticate(ctx, login.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("password-reset session err=%v want unauthorized", err)
	}
	if _, err := service.Login(ctx, "member", "MemberPassword9!"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password err=%v want invalid credentials", err)
	}
	if _, err := service.Login(ctx, "member", "ReplacementPassword9!"); err != nil {
		t.Fatalf("replacement password login: %v", err)
	}
}

func TestConcurrentLoginsLeaveOnlyOneValidSession(t *testing.T) {
	service, database, _ := newTestService(t)
	sqlDB, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	ctx := t.Context()
	const password = "MemberPassword9!"
	user, err := service.CreateUser(ctx, "one-session", password, RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	other, err := service.CreateUser(ctx, "independent", password, RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := service.Login(ctx, other.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	const attempts = 6
	var group sync.WaitGroup
	var logins [attempts]LoginResult
	var loginErrors [attempts]error
	start := make(chan struct{})
	for i := range attempts {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			logins[i], loginErrors[i] = service.Login(ctx, user.Username, password)
		}()
	}
	close(start)
	group.Wait()
	valid := 0
	for i, result := range logins {
		if loginErrors[i] != nil {
			t.Fatalf("login %d: %v", i, loginErrors[i])
		}
		if _, _, err := service.Authenticate(ctx, result.Token); err == nil {
			valid++
		} else if !errors.Is(err, ErrUnauthorized) {
			t.Fatal(err)
		}
	}
	if valid != 1 {
		t.Fatalf("valid sessions = %d, want 1", valid)
	}
	if _, _, err := service.Authenticate(ctx, admin.Token); err != nil {
		t.Fatalf("login for a different account revoked the admin session: %v", err)
	}
}

func TestMigrationKeepsLatestExistingSession(t *testing.T) {
	service, database, now := newTestService(t)
	ctx := t.Context()
	user, err := service.CreateUser(ctx, "migrated", "MemberPassword9!", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Exec("DROP INDEX idx_web_sessions_active_client").Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"old", "new"} {
		if err := database.Create(&WebSession{ID: id, UserID: user.ID, TokenDigest: tokenDigest(id),
			SessionVersion: user.SessionVersion, CreatedAt: *now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Authenticate(ctx, "old"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("older session authentication = %v", err)
	}
	if _, _, err := service.Authenticate(ctx, "new"); err != nil {
		t.Fatalf("newest session authentication = %v", err)
	}
}

func TestWebAndAppSessionsReplaceOnlyTheSameClient(t *testing.T) {
	service, database, _ := newTestService(t)
	const password = "MemberPassword9!"
	ctx := t.Context()
	user, err := service.CreateUser(ctx, "two-clients", password, RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	login := func(client SessionClient) string {
		t.Helper()
		result, err := service.LoginForClient(ctx, user.Username, password, client, false)
		if err != nil {
			t.Fatal(err)
		}
		return result.Token
	}
	check := func(token string, client SessionClient, valid bool) {
		t.Helper()
		principal, session, err := service.Authenticate(ctx, token)
		if valid && (err != nil || principal.Client != client || session.Client != client) {
			t.Fatalf("%s session: %v", client, err)
		}
		if !valid && !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("revoked %s session: %v", client, err)
		}
	}
	web1, app1 := login(SessionWeb), login(SessionApp)
	check(web1, SessionWeb, true)
	check(app1, SessionApp, true)
	web2 := login(SessionWeb)
	check(web1, SessionWeb, false)
	check(app1, SessionApp, true)
	app2 := login(SessionApp)
	check(app1, SessionApp, false)
	check(web2, SessionWeb, true)
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	check(app2, SessionApp, true)
	check(web2, SessionWeb, true)
	if err := service.RevokeUserSessions(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	check(app2, SessionApp, false)
	check(web2, SessionWeb, false)
}

func TestLastEnabledAdminCannotBeDisabledDemotedOrDeleted(t *testing.T) {
	service, _, _ := newTestService(t)
	ctx := context.Background()
	admin, _, err := service.EnsureBootstrapAdmin(ctx, "admin", "CorrectHorse9!")
	if err != nil {
		t.Fatal(err)
	}
	disabled := true
	if _, err := service.UpdateUser(ctx, admin.ID, UserPatch{Disabled: &disabled}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("disable last admin err=%v", err)
	}
	memberRole := RoleMember
	if _, err := service.UpdateUser(ctx, admin.ID, UserPatch{Role: &memberRole}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote last admin err=%v", err)
	}
	if err := service.DeleteUser(ctx, admin.ID, admin.ID); !errors.Is(err, ErrDeleteSelf) {
		t.Fatalf("delete self err=%v", err)
	}
	if err := service.DeleteUser(ctx, "concurrent-admin", admin.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete last admin err=%v", err)
	}
	if _, err := service.CreateUser(ctx, "second-admin", "SecondAdminPassword9!", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	updated, err := service.UpdateUser(ctx, admin.ID, UserPatch{Disabled: &disabled})
	if err != nil || updated.DisabledAt == nil {
		t.Fatalf("disable with another admin user=%+v err=%v", updated, err)
	}
}

func TestUserListShowsLatestLoginCreationTime(t *testing.T) {
	service, _, now := newTestService(t)
	ctx := t.Context()
	member, err := service.CreateUser(ctx, "member-activity", "MemberPassword9!", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Login(ctx, member.Username, "MemberPassword9!"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	result, err := service.Login(ctx, member.Username, "MemberPassword9!")
	if err != nil {
		t.Fatal(err)
	}
	users, err := service.ListUsersWithLastLogin(ctx)
	if err != nil || len(users) != 1 || users[0].ID != member.ID || users[0].LastLoginAt == nil ||
		!users[0].LastLoginAt.Equal(result.Session.CreatedAt) {
		t.Fatalf("latest login list=%+v err=%v", users, err)
	}
}

func TestUsernameUniquenessUsesNormalizedValue(t *testing.T) {
	service, _, _ := newTestService(t)
	ctx := context.Background()
	if _, _, err := service.EnsureBootstrapAdmin(ctx, "Admin", "CorrectHorse9!"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateUser(ctx, " admin ", "AnotherPassword9!", RoleMember); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("duplicate normalized username err=%v", err)
	}
}
