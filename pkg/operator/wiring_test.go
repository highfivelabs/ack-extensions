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

// A reference to a kind ACK serves (pkg/ackmirrors) is read by the manager, so
// its ClusterRole must grant it; the generator writes no marker for one in the
// manager's own service.
func TestMirroredReferencesAreReadable(t *testing.T) {
	root := repoRoot(t)
	refs, err := filepath.Glob(filepath.Join(root, "services/*/pkg/resource/*/references.go"))
	if err != nil || len(refs) == 0 {
		t.Fatalf("no references.go found: %v", err)
	}
	alias := regexp.MustCompile(`(\w+) "github.com/highfivelabs/ack-extensions/services/\w+/pkg/ackmirrors"`)
	for _, f := range refs {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m := alias.FindSubmatch(src)
		if m == nil {
			continue
		}
		svc := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(f)))))
		role, err := os.ReadFile(filepath.Join(root, "config/rbac", svc+"-manager-role.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range regexp.MustCompile(`&`+string(m[1])+`\.(\w+)\{\}`).FindAllSubmatch(src, -1) {
			plural := strings.ToLower(string(k[1])) + "s"
			if !strings.Contains(string(role), "- "+plural+"\n") {
				t.Errorf("%s reads %s, which %s-manager-role.yaml does not grant", f, k[1], svc)
			}
		}
	}
}
