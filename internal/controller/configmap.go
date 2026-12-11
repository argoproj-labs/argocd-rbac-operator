/*
Copyright 2024.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	rbacoperatorv1alpha1 "github.com/argoproj-labs/argocd-rbac-operator/api/v1alpha1"
	"github.com/argoproj-labs/argocd-rbac-operator/internal/controller/common"
)

// getRBACDefaultPolicyCSV will return the Argo CD RBAC default policy CSV.
func getDefaultRBACPolicy() string {
	return common.ArgoCDDefaultRBACPolicy
}

func getRBACPolicyCSV(role *rbacoperatorv1alpha1.ArgoCDRole, rb *rbacoperatorv1alpha1.ArgoCDRoleBinding) (string, error) {
	roleName := fmt.Sprintf("role:%s", role.Name)

	rules, err := buildPolicyStringRules(role, roleName)
	if err != nil {
		return "", err
	}
	subjects, err := buildPolicyStringSubjects(rb, role)
	if err != nil {
		return "", err
	}
	return rules + subjects, nil
}

// buildPolicyStringRules will build the policy string for Rules field of the given role.
// All user supplied values are validated, as they are written verbatim into CSV policy lines.
func buildPolicyStringRules(role *rbacoperatorv1alpha1.ArgoCDRole, roleName string) (string, error) {
	if err := validateArgoCDRole(role); err != nil {
		return "", err
	}
	if err := validatePolicyField("subject", roleName); err != nil {
		return "", err
	}
	policy := ""
	for _, rule := range role.Spec.Rules {
		resource := rule.Resource
		for _, verb := range rule.Verbs {
			for _, object := range rule.Objects {
				policy += fmt.Sprintf("p, %s, %s, %s, %s, allow\n", roleName, resource, verb, object)
			}
		}
	}
	return policy, nil
}

// buildPolicyStringSubjects will build the policy string for Subjects field of the given role.
// All user supplied values are validated, as they are written verbatim into CSV policy lines.
func buildPolicyStringSubjects(rb *rbacoperatorv1alpha1.ArgoCDRoleBinding, role *rbacoperatorv1alpha1.ArgoCDRole) (string, error) {
	if err := validateArgoCDRoleBinding(rb); err != nil {
		return "", err
	}
	policy := ""
	roleName := fmt.Sprintf("role:%s", role.Name)
	for _, subject := range rb.Spec.Subjects {
		switch subject.Kind {
		case "sso":
			policy += fmt.Sprintf("g, %s, %s\n", subject.Name, roleName)
		case "role":
			subjectRoleName := fmt.Sprintf("role:%s", subject.Name)
			policy += fmt.Sprintf("g, %s, %s\n", subjectRoleName, roleName)
		case "local":
			rules, err := buildPolicyStringRules(role, subject.Name)
			if err != nil {
				return "", err
			}
			policy += rules
		}
	}
	return policy, nil
}

// syncPolicyOverlay ensures that the given ConfigMap contains the default policy and the given policy under overlayKey.
// If policyErr is not nil, the policy could not be built safely: the overlay is removed from the ConfigMap
// (fail closed, this also removes any previously written policy) and policyErr is returned as a terminal error,
// so the request is not retried until the offending resource changes.
func syncPolicyOverlay(c client.Client, cm *corev1.ConfigMap, overlayKey, policy string, policyErr error) error {
	changed := false

	if cm.Data == nil {
		cm.Data = make(map[string]string)
	}

	// Default Policy String
	if cm.Data[common.ArgoCDKeyRBACPolicyCSV] != getDefaultRBACPolicy() {
		cm.Data[common.ArgoCDKeyRBACPolicyCSV] = getDefaultRBACPolicy()
		changed = true
	}
	// Policy OverlayKey CSV
	if policyErr != nil {
		if _, ok := cm.Data[overlayKey]; ok {
			delete(cm.Data, overlayKey)
			changed = true
		}
	} else if cm.Data[overlayKey] != policy {
		cm.Data[overlayKey] = policy
		changed = true
	}

	if changed {
		if err := c.Update(context.TODO(), cm); err != nil {
			return err
		}
	}
	if policyErr != nil {
		return reconcile.TerminalError(policyErr)
	}
	return nil
}

func policyOverlayKey(role *rbacoperatorv1alpha1.ArgoCDRole) string {
	return fmt.Sprintf("policy.%s.%s.csv", role.Namespace, role.Name)
}

// newConfigMap will return a new ConfigMap resource.
func newConfigMap(name, namespace string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
	}
}

// reconcileRBACConfigMap will ensure that the ArgoCD RBAC ConfigMap is up-to-date.
func (r *ArgoCDRoleReconciler) reconcileRBACConfigMap(cm *corev1.ConfigMap, role *rbacoperatorv1alpha1.ArgoCDRole) error {
	policy, err := buildPolicyStringRules(role, fmt.Sprintf("role:%s", role.Name))
	return syncPolicyOverlay(r.Client, cm, policyOverlayKey(role), policy, err)
}

// reconcileRBACConfigMapWithRoleBinding will ensure that the ArgoCD RBAC ConfigMap is up-to-date.
func (r *ArgoCDRoleReconciler) reconcileRBACConfigMapWithRoleBinding(cm *corev1.ConfigMap, role *rbacoperatorv1alpha1.ArgoCDRole, rb *rbacoperatorv1alpha1.ArgoCDRoleBinding) error {
	policy, err := getRBACPolicyCSV(role, rb)
	return syncPolicyOverlay(r.Client, cm, policyOverlayKey(role), policy, err)
}

// reconcileRBACConfigMap will ensure that the ArgoCD RBAC ConfigMap is up-to-date.
func (r *ArgoCDRoleBindingReconciler) reconcileRBACConfigMap(cm *corev1.ConfigMap, rb *rbacoperatorv1alpha1.ArgoCDRoleBinding, role *rbacoperatorv1alpha1.ArgoCDRole) error {
	policy, err := getRBACPolicyCSV(role, rb)
	return syncPolicyOverlay(r.Client, cm, policyOverlayKey(role), policy, err)
}

// reconcileRBACConfigMapForBuiltInRole will ensure that the ArgoCD RBAC ConfigMap is up-to-date.
func (r *ArgoCDRoleBindingReconciler) reconcileRBACConfigMapForBuiltInRole(cm *corev1.ConfigMap, rb *rbacoperatorv1alpha1.ArgoCDRoleBinding, role *rbacoperatorv1alpha1.ArgoCDRole) error {
	policy, err := buildPolicyStringSubjects(rb, role)
	return syncPolicyOverlay(r.Client, cm, policyOverlayKey(role), policy, err)
}

// IsObjectFound will perform a basic check that the given object exists via the Kubernetes API.
// If an error occurs as part of the check, the function will return false.
func IsObjectFound(client client.Client, namespace string, name string, obj client.Object) bool {
	return !apierrors.IsNotFound(FetchObject(client, namespace, name, obj))
}

// FetchObject will retrieve the object with the given namespace and name using the Kubernetes API.
// The result will be stored in the given object.
func FetchObject(client client.Client, namespace string, name string, obj client.Object) error {
	return client.Get(context.TODO(), types.NamespacedName{Namespace: namespace, Name: name}, obj)
}

// createBuiltInAdminRole will return a new built-in ArgoCDRole with admin permissions.
func (r *ArgoCDRoleBindingReconciler) createBuiltInAdminRole(rbNamespace string) *rbacoperatorv1alpha1.ArgoCDRole {
	return &rbacoperatorv1alpha1.ArgoCDRole{
		ObjectMeta: metav1.ObjectMeta{
			Name:      common.ArgoCDRoleAdmin,
			Namespace: rbNamespace,
		},
		Spec: rbacoperatorv1alpha1.ArgoCDRoleSpec{
			Rules: []rbacoperatorv1alpha1.GlobalRule{
				{
					Resource: "applications",
					Verbs:    []string{"override", "sync", "create", "update", "delete", "action", "get"},
					Objects:  []string{"*/*"},
				},
				{
					Resource: "applicationsets",
					Verbs:    []string{"create", "update", "delete", "get"},
					Objects:  []string{"*/*"},
				},
				{
					Resource: "certificates",
					Verbs:    []string{"create", "update", "delete", "get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "clusters",
					Verbs:    []string{"create", "update", "delete", "get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "repositories",
					Verbs:    []string{"create", "update", "delete", "get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "projects",
					Verbs:    []string{"create", "update", "delete", "get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "accounts",
					Verbs:    []string{"update", "get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "gpgkeys",
					Verbs:    []string{"create", "get", "delete"},
					Objects:  []string{"*"},
				},
				{
					Resource: "exec",
					Verbs:    []string{"create"},
					Objects:  []string{"*/*"},
				},
				{
					Resource: "logs",
					Verbs:    []string{"get"},
					Objects:  []string{"*/*"},
				},
			},
		},
	}
}

// createBuiltInReadOnlyRole will return a new built-in ArgoCDRole with read-only permissions.
func (r *ArgoCDRoleBindingReconciler) createBuiltInReadOnlyRole(rbNamespace string) *rbacoperatorv1alpha1.ArgoCDRole {
	return &rbacoperatorv1alpha1.ArgoCDRole{
		ObjectMeta: metav1.ObjectMeta{
			Name:      common.ArgoCDRoleReadOnly,
			Namespace: rbNamespace,
		},
		Spec: rbacoperatorv1alpha1.ArgoCDRoleSpec{
			Rules: []rbacoperatorv1alpha1.GlobalRule{
				{
					Resource: "applications",
					Verbs:    []string{"get"},
					Objects:  []string{"*/*"},
				},
				{
					Resource: "certificates",
					Verbs:    []string{"get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "clusters",
					Verbs:    []string{"get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "repositories",
					Verbs:    []string{"get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "projects",
					Verbs:    []string{"get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "accounts",
					Verbs:    []string{"get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "gpgkeys",
					Verbs:    []string{"get"},
					Objects:  []string{"*"},
				},
				{
					Resource: "logs",
					Verbs:    []string{"get"},
					Objects:  []string{"*/*"},
				},
			},
		},
	}
}
