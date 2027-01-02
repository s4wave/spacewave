package rbac

import (
	"strconv"
	"testing"
)

func buildRBACBenchData(n int) ([]*RbacRole, []*RbacRoleBinding) {
	roles := make([]*RbacRole, n)
	bindings := make([]*RbacRoleBinding, n)
	for i := range n {
		id := "role-" + strconv.Itoa(i)
		verb := "other"
		if i == n-1 {
			verb = VerbRead
		}
		roles[i] = &RbacRole{
			Id: id,
			Rules: []*RbacRule{
				{ResourceType: ResourceTypeSharedObject, Verbs: []string{verb}},
			},
		}
		bindings[i] = &RbacRoleBinding{RoleId: id}
	}
	return roles, bindings
}

func TestCheckAccessFirstMatchingRoleWins(t *testing.T) {
	roles := []*RbacRole{
		{Id: "dup", Rules: []*RbacRule{{ResourceType: ResourceTypeSharedObject, Verbs: []string{"none"}}}},
		{Id: "dup", Rules: []*RbacRule{{ResourceType: ResourceTypeSharedObject, Verbs: []string{VerbRead}}}},
	}
	bindings := []*RbacRoleBinding{{RoleId: "dup"}, {RoleId: "dup"}}
	res := CheckAccess(roles, bindings, ResourceTypeSharedObject, VerbRead)
	if res.Allowed {
		t.Fatal("CheckAccess did not preserve first-role-wins semantics on duplicate role IDs")
	}
}

func BenchmarkCheckAccessScaling(b *testing.B) {
	for _, n := range []int{200, 2000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			roles, bindings := buildRBACBenchData(n)
			b.ResetTimer()
			for b.Loop() {
				res := CheckAccess(roles, bindings, ResourceTypeSharedObject, VerbRead)
				if !res.Allowed {
					b.Fatal("expected allowed")
				}
			}
		})
	}
}
