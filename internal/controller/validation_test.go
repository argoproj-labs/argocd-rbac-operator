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
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	argocdv1alpha "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	rbacoperatorv1alpha1 "github.com/argoproj-labs/argocd-rbac-operator/api/v1alpha1"
	"github.com/argoproj-labs/argocd-rbac-operator/internal/controller/common"
)

// injectedPolicy is a value that would add an additional admin grant if written verbatim into a CSV policy.
const injectedPolicy = "get\np, role:admin, *, *, *, allow"

// injectedSubject is a subject name that would bind the attacker to the admin role if written verbatim into a CSV policy.
const injectedSubject = "attacker\ng, attacker, role:admin"

var policyFieldCases = []struct {
	value string
	valid bool
}{
	{"get", true},
	{"*", true},
	{"*/*", true},
	{"my-project/app-*", true},
	{"action/apps/Deployment/restart", true},
	{"update/*", true},
	{"https://kubernetes.default.svc", true},
	{"git@github.com:org/repo.git", true},
	{"my-org:Team Name", true},
	{"role:admin", true},
	{"", true},
	{injectedPolicy, false},
	{"get\rp, role:admin, *, *, *, allow", false},
	{"get, *", false},
	{"a\"b", false},
	{"a\tb", false},
	{"a\x00b", false},
	{"a\x7fb", false},
	{"a\u0085b", false},
	{"a\u2028b", false},
	{"a\xffb", false},
}

func TestValidatePolicyField(t *testing.T) {
	for _, tc := range policyFieldCases {
		err := validatePolicyField("field", tc.value)
		if tc.valid {
			assert.NoError(t, err, "value %q", tc.value)
		} else {
			assert.Error(t, err, "value %q", tc.value)
		}
	}
}

// TestCRDPatternsMatchControllerValidation ensures that the CRD schema patterns reject the same values as the
// controller (the controller is the authoritative check, as CRDs shipped in the Helm chart are not upgraded by Helm)
// and that the Helm chart CRDs are in sync with the generated ones.
func TestCRDPatternsMatchControllerValidation(t *testing.T) {
	crdDir := filepath.Join("..", "..", "config", "crd", "bases")
	helmCRDDir := filepath.Join("..", "..", "helm", "argocd-rbac-operator", "crds")

	entries, err := os.ReadDir(crdDir)
	require.NoError(t, err)

	patterns := 0
	for _, entry := range entries {
		crd, err := os.ReadFile(filepath.Join(crdDir, entry.Name()))
		require.NoError(t, err)
		helmCRD, err := os.ReadFile(filepath.Join(helmCRDDir, entry.Name()))
		require.NoError(t, err)
		assert.Equal(t, string(crd), string(helmCRD), "helm CRD %s is out of sync, run 'task generate'", entry.Name())

		for _, line := range strings.Split(string(crd), "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "pattern: ") {
				continue
			}
			patterns++
			re, err := regexp.Compile(strings.TrimPrefix(trimmed, "pattern: "))
			require.NoError(t, err)
			for _, tc := range policyFieldCases {
				if strings.ContainsAny(tc.value, "\u2028\u2029") || !utf8.ValidString(tc.value) {
					continue // only enforced by the controller
				}
				assert.Equal(t, tc.valid, re.MatchString(tc.value), "%s: pattern %s, value %q", entry.Name(), re, tc.value)
			}
		}
	}
	// verbs and objects of both role kinds, role binding subject name, project role binding appProjectRef and groups
	assert.Equal(t, 7, patterns)
}

func makeTestRBACConfigMapWithOverlay(overlay string) *corev1.ConfigMap {
	cm := makeTestRBACConfigMap()
	cm.Data["policy."+testNamespace+"."+testRoleName+".csv"] = overlay
	return cm
}

func assertTerminal(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.True(t, errors.Is(err, reconcile.TerminalError(nil)), "expected terminal error, got %v", err)
}

func assertSyncedFalse(t *testing.T, conditions []rbacoperatorv1alpha1.Condition) {
	t.Helper()
	for _, c := range conditions {
		if c.Type == rbacoperatorv1alpha1.TypeSynced {
			assert.Equal(t, corev1.ConditionFalse, c.Status)
			assert.Equal(t, rbacoperatorv1alpha1.ReasonReconcileError, c.Reason)
			assert.Contains(t, c.Message, "control characters")
			return
		}
	}
	t.Fatalf("no Synced condition in %v", conditions)
}

func getTestCM(t *testing.T, c client.Client) *corev1.ConfigMap {
	t.Helper()
	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.TODO(), types.NamespacedName{Name: testRBACCMName, Namespace: testRBACCMNamespace}, cm))
	return cm
}

func TestArgoCDRoleReconciler_RejectsPolicyInjection(t *testing.T) {
	logf.SetLogger(ZapLogger(true))
	argocdRole := makeTestRole(addFinalizerRole(), func(r *rbacoperatorv1alpha1.ArgoCDRole) {
		r.Spec.Rules[0].Verbs = []string{injectedPolicy}
	})

	scheme := makeTestReconcilerScheme(rbacoperatorv1alpha1.AddToScheme)
	client := makeTestReconcilerClient(scheme, []client.Object{argocdRole}, []client.Object{argocdRole})
	reconciler := makeTestArgoCDRoleReconciler(client, scheme)

	assert.NoError(t, reconciler.Create(context.TODO(), makeTestArgoCDNamespace()))
	// simulate a policy that was injected before the operator was upgraded
	assert.NoError(t, reconciler.Create(context.TODO(), makeTestRBACConfigMapWithOverlay("p, role:test-role, applications, get\np, role:admin, *, *, *, allow, */*, allow\n")))

	_, err := reconciler.Reconcile(context.TODO(), reconcile.Request{NamespacedName: types.NamespacedName{Name: argocdRole.Name, Namespace: argocdRole.Namespace}})
	assertTerminal(t, err)

	assert.Equal(t, map[string]string{common.ArgoCDKeyRBACPolicyCSV: ""}, getTestCM(t, client).Data)

	roleRes := &rbacoperatorv1alpha1.ArgoCDRole{}
	require.NoError(t, reconciler.Get(context.TODO(), types.NamespacedName{Name: argocdRole.Name, Namespace: argocdRole.Namespace}, roleRes))
	assertSyncedFalse(t, roleRes.Status.Conditions)
}

func TestArgoCDRoleReconciler_RejectsPolicyInjectionFromRoleBinding(t *testing.T) {
	logf.SetLogger(ZapLogger(true))
	argocdRole := makeTestRole(addFinalizerRole(), addRoleBinding(testRoleBindingName))
	argocdRoleBinding := makeTestRoleBindingWithSSOSubject(addFinalizerRoleBinding(), func(rb *rbacoperatorv1alpha1.ArgoCDRoleBinding) {
		rb.Spec.Subjects[0].Name = injectedSubject
	})

	scheme := makeTestReconcilerScheme(rbacoperatorv1alpha1.AddToScheme)
	client := makeTestReconcilerClient(scheme, []client.Object{argocdRole, argocdRoleBinding}, []client.Object{argocdRole, argocdRoleBinding})
	reconciler := makeTestArgoCDRoleReconciler(client, scheme)

	assert.NoError(t, reconciler.Create(context.TODO(), makeTestArgoCDNamespace()))
	assert.NoError(t, reconciler.Create(context.TODO(), makeTestRBACConfigMapWithOverlay("g, attacker, role:admin\n")))

	_, err := reconciler.Reconcile(context.TODO(), reconcile.Request{NamespacedName: types.NamespacedName{Name: argocdRole.Name, Namespace: argocdRole.Namespace}})
	assertTerminal(t, err)
	assert.Equal(t, map[string]string{common.ArgoCDKeyRBACPolicyCSV: ""}, getTestCM(t, client).Data)
}

func TestArgoCDRoleBindingReconciler_RejectsSubjectInjection(t *testing.T) {
	for _, kind := range []string{"sso", "role", "local"} {
		t.Run(kind, func(t *testing.T) {
			logf.SetLogger(ZapLogger(true))
			argocdRole := makeTestRole()
			argocdRoleBinding := makeTestRoleBindingWithSSOSubject(addFinalizerRoleBinding(), func(rb *rbacoperatorv1alpha1.ArgoCDRoleBinding) {
				rb.Spec.Subjects[0] = rbacoperatorv1alpha1.GlobalSubject{Kind: kind, Name: injectedSubject}
			})

			scheme := makeTestReconcilerScheme(rbacoperatorv1alpha1.AddToScheme)
			client := makeTestReconcilerClient(scheme, []client.Object{argocdRole, argocdRoleBinding}, []client.Object{argocdRole, argocdRoleBinding})
			reconciler := makeTestArgoCDRoleBindingReconciler(client, scheme)

			assert.NoError(t, reconciler.Create(context.TODO(), makeTestArgoCDNamespace()))
			assert.NoError(t, reconciler.Create(context.TODO(), makeTestRBACConfigMapWithOverlay("g, attacker, role:admin\n")))

			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: argocdRoleBinding.Name, Namespace: argocdRoleBinding.Namespace}}
			_, err := reconciler.Reconcile(context.TODO(), req)
			assertTerminal(t, err)
			assert.Equal(t, map[string]string{common.ArgoCDKeyRBACPolicyCSV: ""}, getTestCM(t, client).Data)

			rbRes := &rbacoperatorv1alpha1.ArgoCDRoleBinding{}
			require.NoError(t, reconciler.Get(context.TODO(), req.NamespacedName, rbRes))
			assertSyncedFalse(t, rbRes.Status.Conditions)
		})
	}
}

func TestArgoCDRoleBindingReconciler_BuiltInRoleRejectsSubjectInjection(t *testing.T) {
	logf.SetLogger(ZapLogger(true))
	argocdRoleBinding := makeTestRoleBindingForBuiltInReadOnly(addFinalizerRoleBinding(), func(rb *rbacoperatorv1alpha1.ArgoCDRoleBinding) {
		rb.Spec.Subjects[0] = rbacoperatorv1alpha1.GlobalSubject{Kind: "sso", Name: injectedSubject}
	})

	scheme := makeTestReconcilerScheme(rbacoperatorv1alpha1.AddToScheme)
	client := makeTestReconcilerClient(scheme, []client.Object{argocdRoleBinding}, []client.Object{argocdRoleBinding})
	reconciler := makeTestArgoCDRoleBindingReconciler(client, scheme)

	assert.NoError(t, reconciler.Create(context.TODO(), makeTestArgoCDNamespace()))
	assert.NoError(t, reconciler.Create(context.TODO(), makeTestRBACConfigMap()))

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: argocdRoleBinding.Name, Namespace: argocdRoleBinding.Namespace}}
	_, err := reconciler.Reconcile(context.TODO(), req)
	assertTerminal(t, err)
	assert.Equal(t, map[string]string{common.ArgoCDKeyRBACPolicyCSV: ""}, getTestCM(t, client).Data)

	rbRes := &rbacoperatorv1alpha1.ArgoCDRoleBinding{}
	require.NoError(t, reconciler.Get(context.TODO(), req.NamespacedName, rbRes))
	assertSyncedFalse(t, rbRes.Status.Conditions)
}

func TestArgoCDProjectRoleBindingReconciler_RejectsPolicyInjection(t *testing.T) {
	cases := map[string]struct {
		roleOpt    argocdProjectRoleOpt
		bindingOpt argocdProjectRoleBindingOpt
	}{
		"object": {
			roleOpt: func(r *rbacoperatorv1alpha1.ArgoCDProjectRole) {
				r.Spec.Rules[0].Objects = []string{"*/*, allow\ng, attacker, role:admin"}
			},
			bindingOpt: func(*rbacoperatorv1alpha1.ArgoCDProjectRoleBinding) {},
		},
		"group": {
			roleOpt: func(*rbacoperatorv1alpha1.ArgoCDProjectRole) {},
			bindingOpt: func(rb *rbacoperatorv1alpha1.ArgoCDProjectRoleBinding) {
				rb.Spec.Subjects[0].Groups = []string{injectedSubject}
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			logf.SetLogger(ZapLogger(true))
			argocdProjectRoleBinding := makeTestProjectRoleBinding(addFinalizerProjectRoleBinding(), addBoundAppProjects([]string{testAppProjectName}), tc.bindingOpt)
			argocdProjectRole := makeTestProjectRole(tc.roleOpt)

			scheme := makeTestReconcilerScheme(rbacoperatorv1alpha1.AddToScheme, addArgoCDPkgToScheme())
			client := makeTestReconcilerClient(scheme, []client.Object{argocdProjectRoleBinding}, []client.Object{argocdProjectRoleBinding, argocdProjectRole})
			reconciler := makeTestArgoCDProjectRoleBindingReconciler(client, scheme)

			assert.NoError(t, reconciler.Create(context.TODO(), argocdProjectRole))
			// the role was written to the AppProject before (e.g. before the operator was upgraded)
			assert.NoError(t, reconciler.Create(context.TODO(), makeTestAppProject(addTestRoleToAppProject())))

			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: argocdProjectRoleBinding.Name, Namespace: argocdProjectRoleBinding.Namespace}}
			res, err := reconciler.Reconcile(context.TODO(), req)
			assert.NoError(t, err)
			assert.Positive(t, res.RequeueAfter)

			appProject := &argocdv1alpha.AppProject{}
			require.NoError(t, reconciler.Get(context.TODO(), types.NamespacedName{Name: testAppProjectName, Namespace: testNamespace}, appProject))
			assert.Equal(t, makeTestAppProject().Spec.Roles, appProject.Spec.Roles)

			rbRes := &rbacoperatorv1alpha1.ArgoCDProjectRoleBinding{}
			require.NoError(t, reconciler.Get(context.TODO(), req.NamespacedName, rbRes))
			assert.Empty(t, rbRes.Status.AppProjectsBound)
			assertSyncedFalse(t, rbRes.Status.Conditions)
		})
	}
}
