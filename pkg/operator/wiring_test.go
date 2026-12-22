// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package operator

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A kind reaches a cluster only if its CRD is installed, the operator has its
// service's manager image and may bind the manager's role. Each of those is a
// list by hand; every service hack/generate.sh builds must be in them.
func TestEveryServiceIsDeployed(t *testing.T) {
	root := repoRoot(t)
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	m := regexp.MustCompile(`(?m)^SERVICES=\(([^)]*)\)`).FindStringSubmatch(read("hack/generate.sh"))
	if m == nil {
		t.Fatal("no SERVICES in hack/generate.sh")
	}
	deployment, rbac := read("config/operator/operator.yaml"), read("config/operator/rbac.yaml")
	roles := read("config/rbac/kustomization.yaml")
	for _, svc := range strings.Fields(m[1]) {
		if !strings.Contains(deployment, "- name: MANAGER_IMAGE_"+strings.ToUpper(svc)+"\n") {
			t.Errorf("%s: no MANAGER_IMAGE_ in config/operator/operator.yaml", svc)
		}
		if !strings.Contains(rbac, `"`+ManagerRole(svc)+`"`) {
			t.Errorf("%s: the operator may not bind %s (config/operator/rbac.yaml)", svc, ManagerRole(svc))
		}
		if !strings.Contains(roles, "- "+svc+"-manager-role.yaml") {
			t.Errorf("%s: its role is not in config/rbac/kustomization.yaml", svc)
		}
	}

	crds, err := os.ReadDir(filepath.Join(root, "config/crds/bases"))
	if err != nil {
		t.Fatal(err)
	}
	installed := strings.Fields(read("config/crds/kustomization.yaml"))
	for _, f := range crds {
		if !slices.Contains(installed, "bases/"+f.Name()) {
			t.Errorf("%s is not in config/crds/kustomization.yaml", f.Name())
		}
	}
}
