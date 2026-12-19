package access

import (
	"fmt"
	"slices"

	rbacv1 "k8s.io/api/rbac/v1"

	recordsv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/records/v1alpha1"
)

// bootstrapLabel marks the roles and bindings that Kubernetes creates in every
// cluster, which grant discovery and similar permissions to all users.
const bootstrapLabel = "kubernetes.io/bootstrapping"

// RBAC resolves the RBAC rules that apply to service accounts.
type RBAC struct {
	roles               map[string]*rbacv1.Role
	clusterRoles        map[string]*rbacv1.ClusterRole
	roleBindings        []rbacv1.RoleBinding
	clusterRoleBindings []rbacv1.ClusterRoleBinding
}

// NewRBAC indexes the cluster's roles and bindings.
func NewRBAC(roles []rbacv1.Role, clusterRoles []rbacv1.ClusterRole,
	roleBindings []rbacv1.RoleBinding, clusterRoleBindings []rbacv1.ClusterRoleBinding) *RBAC {
	r := &RBAC{
		roles:               make(map[string]*rbacv1.Role, len(roles)),
		clusterRoles:        make(map[string]*rbacv1.ClusterRole, len(clusterRoles)),
		roleBindings:        roleBindings,
		clusterRoleBindings: clusterRoleBindings,
	}
	for i := range roles {
		r.roles[roles[i].Namespace+"/"+roles[i].Name] = &roles[i]
	}
	for i := range clusterRoles {
		r.clusterRoles[clusterRoles[i].Name] = &clusterRoles[i]
	}
	return r
}

// Permissions returns the rules that apply to a service account, excluding
// those of the cluster's default bindings. Rules of role bindings apply in the
// binding's namespace, rules of cluster role bindings in all namespaces.
func (r *RBAC) Permissions(namespace, serviceAccount string) []recordsv1alpha1.Permission {
	if r == nil {
		return nil
	}
	var out []recordsv1alpha1.Permission
	for i := range r.roleBindings {
		b := &r.roleBindings[i]
		if b.Labels[bootstrapLabel] != "" || !appliesTo(b.Subjects, b.Namespace, namespace, serviceAccount) {
			continue
		}
		rules, role := r.roleRules(b.Namespace, b.RoleRef)
		via := fmt.Sprintf("RoleBinding/%s/%s → %s", b.Namespace, b.Name, role)
		for _, rule := range rules {
			out = append(out, permission(b.Namespace, rule, via))
		}
	}
	for i := range r.clusterRoleBindings {
		b := &r.clusterRoleBindings[i]
		if b.Labels[bootstrapLabel] != "" || !appliesTo(b.Subjects, "", namespace, serviceAccount) {
			continue
		}
		rules, role := r.roleRules("", b.RoleRef)
		via := fmt.Sprintf("ClusterRoleBinding/%s → %s", b.Name, role)
		for _, rule := range rules {
			out = append(out, permission("", rule, via))
		}
	}
	return out
}

// roleRules returns the rules of the role a binding refers to, and the role as
// Kind/name.
func (r *RBAC) roleRules(namespace string, ref rbacv1.RoleRef) ([]rbacv1.PolicyRule, string) {
	switch ref.Kind {
	case "Role":
		if role := r.roles[namespace+"/"+ref.Name]; role != nil {
			return role.Rules, "Role/" + ref.Name
		}
	case "ClusterRole":
		if role := r.clusterRoles[ref.Name]; role != nil {
			return role.Rules, "ClusterRole/" + ref.Name
		}
	}
	return nil, ref.Kind + "/" + ref.Name
}

// appliesTo reports whether a binding's subjects include a service account,
// directly or through the groups that all service accounts belong to.
func appliesTo(subjects []rbacv1.Subject, bindingNamespace, namespace, serviceAccount string) bool {
	for _, s := range subjects {
		switch s.Kind {
		case rbacv1.ServiceAccountKind:
			ns := s.Namespace
			if ns == "" {
				ns = bindingNamespace
			}
			if s.Name == serviceAccount && ns == namespace {
				return true
			}
		case rbacv1.GroupKind:
			switch s.Name {
			case "system:serviceaccounts", "system:serviceaccounts:" + namespace, "system:authenticated":
				return true
			}
		}
	}
	return false
}

func permission(namespace string, rule rbacv1.PolicyRule, via string) recordsv1alpha1.Permission {
	return recordsv1alpha1.Permission{
		Namespace:       namespace,
		APIGroups:       rule.APIGroups,
		Resources:       rule.Resources,
		ResourceNames:   rule.ResourceNames,
		NonResourceURLs: rule.NonResourceURLs,
		Verbs:           rule.Verbs,
		Via:             via,
	}
}

// readVerbs are the verbs that disclose the content of secrets.
var readVerbs = []string{"get", "list", "watch"}

// secretAccess returns the secrets that a permission allows reading.
func secretAccess(p *recordsv1alpha1.Permission) []recordsv1alpha1.SecretAccess {
	if len(p.NonResourceURLs) > 0 || !anyOf(p.APIGroups, "", "*") || !anyOf(p.Resources, "secrets", "*") {
		return nil
	}
	var verbs []string
	for _, v := range readVerbs {
		if anyOf(p.Verbs, v, "*") {
			verbs = append(verbs, v)
		}
	}
	if len(verbs) == 0 {
		return nil
	}
	ns := p.Namespace
	if ns == "" {
		ns = "*"
	}
	names := p.ResourceNames
	if len(names) == 0 {
		names = []string{"*"}
	}
	out := make([]recordsv1alpha1.SecretAccess, 0, len(names))
	for _, name := range names {
		out = append(out, recordsv1alpha1.SecretAccess{Namespace: ns, Name: name, Verbs: verbs, Via: p.Via})
	}
	return out
}

func anyOf(values []string, candidates ...string) bool {
	for _, c := range candidates {
		if slices.Contains(values, c) {
			return true
		}
	}
	return false
}
