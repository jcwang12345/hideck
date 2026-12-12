package identity

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDepartmentTreeAndUserMembership(t *testing.T) {
	service, _, _ := newTestService(t)
	ctx := t.Context()
	first, err := service.SaveEnterprise(ctx, "", "First enterprise")
	require.NoError(t, err)
	second, err := service.SaveEnterprise(ctx, "", "Second enterprise")
	require.NoError(t, err)
	root, err := service.SaveDepartment(ctx, first.ID, "", "", "Operations")
	require.NoError(t, err)
	child, err := service.SaveDepartment(ctx, first.ID, "", root.ID, "Support")
	require.NoError(t, err)
	leaf, err := service.SaveDepartment(ctx, first.ID, "", child.ID, "Team A")
	require.NoError(t, err)
	foreign, err := service.SaveDepartment(ctx, second.ID, "", "", "Support")
	require.NoError(t, err)
	_, err = service.SaveDepartment(ctx, first.ID, "", root.ID, " support ")
	require.ErrorIs(t, err, ErrDepartmentTaken)
	_, err = service.SaveDepartment(ctx, first.ID, root.ID, leaf.ID, root.Name)
	require.ErrorIs(t, err, ErrDepartmentInvalid)
	_, err = service.SaveDepartment(ctx, first.ID, child.ID, foreign.ID, child.Name)
	require.ErrorIs(t, err, ErrDepartmentInvalid)
	_, err = service.SaveDepartment(ctx, first.ID, foreign.ID, "", foreign.Name)
	require.ErrorIs(t, err, ErrDepartmentNotFound)
	require.ErrorIs(t, service.DeleteDepartment(ctx, first.ID, root.ID), ErrDepartmentInUse)

	user, err := service.CreateUserWithDepartment(ctx, "staff", "", "Staff-test-only9!", RoleMember, first.ID, EnterpriseEmployee, leaf.ID)
	require.NoError(t, err)
	require.Equal(t, leaf.ID, ViewUser(user).DepartmentID)
	require.ErrorIs(t, service.DeleteDepartment(ctx, first.ID, leaf.ID), ErrDepartmentInUse)
	require.ErrorIs(t, service.DeleteEnterprise(ctx, first.ID), ErrEnterpriseInUse)
	_, err = service.UpdateUser(ctx, user.ID, UserPatch{DepartmentID: &foreign.ID})
	require.ErrorIs(t, err, ErrDepartmentInvalid)
	updated, err := service.UpdateUser(ctx, user.ID, UserPatch{DepartmentID: &child.ID})
	require.NoError(t, err)
	require.Equal(t, child.ID, updated.DepartmentID)
	require.Equal(t, user.SessionVersion, updated.SessionVersion)
	require.NoError(t, service.DeleteDepartment(ctx, first.ID, leaf.ID))
	updated, err = service.UpdateUser(ctx, user.ID, UserPatch{EnterpriseID: &second.ID})
	require.NoError(t, err)
	require.Empty(t, updated.DepartmentID)
	require.NoError(t, service.DeleteDepartment(ctx, first.ID, child.ID))
	require.NoError(t, service.DeleteDepartment(ctx, first.ID, root.ID))
	require.NoError(t, service.DeleteEnterprise(ctx, first.ID))
}
