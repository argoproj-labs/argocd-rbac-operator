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
	"fmt"
	"unicode"
	"unicode/utf8"

	rbacoperatorv1alpha1 "github.com/argoproj-labs/argocd-rbac-operator/api/v1alpha1"
)

// validatePolicyField returns an error if value cannot be embedded verbatim as a single field of an
// Argo CD (Casbin) CSV policy line.
//
// Argo CD splits RBAC policies into lines and parses every line with encoding/csv. User supplied values
// that contain line breaks, commas or double quotes would therefore change the structure of the generated
// policy, e.g. inject additional "p" or "g" lines granting arbitrary permissions. Such values never
// produced a valid policy, so they are rejected. Other control characters are rejected as well since they
// have no legitimate use in Argo CD subjects, resources, actions or objects.
func validatePolicyField(field, value string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("invalid %s %q: value is not valid UTF-8", field, value)
	}
	for _, r := range value {
		if r == ',' || r == '"' || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) {
			return fmt.Errorf("invalid %s %q: commas, double quotes and control characters (including line breaks) are not allowed", field, value)
		}
	}
	return nil
}

func validateRuleFields(index int, resource string, verbs, objects []string) error {
	if err := validatePolicyField(fmt.Sprintf("spec.rules[%d].resource", index), resource); err != nil {
		return err
	}
	for j, verb := range verbs {
		if err := validatePolicyField(fmt.Sprintf("spec.rules[%d].verbs[%d]", index, j), verb); err != nil {
			return err
		}
	}
	for j, object := range objects {
		if err := validatePolicyField(fmt.Sprintf("spec.rules[%d].objects[%d]", index, j), object); err != nil {
			return err
		}
	}
	return nil
}

// validateArgoCDRole ensures all values of the role that are written into policy lines are safe.
func validateArgoCDRole(role *rbacoperatorv1alpha1.ArgoCDRole) error {
	for i, rule := range role.Spec.Rules {
		if err := validateRuleFields(i, rule.Resource, rule.Verbs, rule.Objects); err != nil {
			return fmt.Errorf("ArgoCDRole %s/%s: %w", role.Namespace, role.Name, err)
		}
	}
	return nil
}

// validateArgoCDRoleBinding ensures all values of the role binding that are written into policy lines are safe.
func validateArgoCDRoleBinding(rb *rbacoperatorv1alpha1.ArgoCDRoleBinding) error {
	for i, subject := range rb.Spec.Subjects {
		if err := validatePolicyField(fmt.Sprintf("spec.subjects[%d].name", i), subject.Name); err != nil {
			return fmt.Errorf("ArgoCDRoleBinding %s/%s: %w", rb.Namespace, rb.Name, err)
		}
	}
	return nil
}

// validateArgoCDProjectRole ensures all values of the project role that are written into policy lines are safe.
func validateArgoCDProjectRole(pr *rbacoperatorv1alpha1.ArgoCDProjectRole) error {
	for i, rule := range pr.Spec.Rules {
		if err := validateRuleFields(i, rule.Resource, rule.Verbs, rule.Objects); err != nil {
			return fmt.Errorf("ArgoCDProjectRole %s/%s: %w", pr.Namespace, pr.Name, err)
		}
	}
	return nil
}

// validateArgoCDProjectRoleBinding ensures all values of the project role binding that are written into
// AppProject policies are safe.
func validateArgoCDProjectRoleBinding(prb *rbacoperatorv1alpha1.ArgoCDProjectRoleBinding) error {
	for i, subject := range prb.Spec.Subjects {
		if err := validatePolicyField(fmt.Sprintf("spec.subjects[%d].appProjectRef", i), subject.AppProjectRef); err != nil {
			return fmt.Errorf("ArgoCDProjectRoleBinding %s/%s: %w", prb.Namespace, prb.Name, err)
		}
		if err := validateGroups(fmt.Sprintf("spec.subjects[%d].groups", i), subject.Groups); err != nil {
			return fmt.Errorf("ArgoCDProjectRoleBinding %s/%s: %w", prb.Namespace, prb.Name, err)
		}
	}
	return nil
}

func validateGroups(field string, groups []string) error {
	for i, group := range groups {
		if err := validatePolicyField(fmt.Sprintf("%s[%d]", field, i), group); err != nil {
			return err
		}
	}
	return nil
}
