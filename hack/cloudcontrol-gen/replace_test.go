// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	"sigs.k8s.io/yaml"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

// replacements are the kinds that take over a kind ACK serves (BND-509,
// docs/cloudcontrol-replacements.md), with the ACK kind each replaces.
var replacements = map[string]string{
	"AWS::EC2::VPC":           "VPC.ec2.services.k8s.aws",
	"AWS::EC2::Subnet":        "Subnet.ec2.services.k8s.aws",
	"AWS::EC2::SecurityGroup": "SecurityGroup.ec2.services.k8s.aws",
	"AWS::EC2::RouteTable":    "RouteTable.ec2.services.k8s.aws",
	"AWS::EC2::NatGateway":    "NATGateway.ec2.services.k8s.aws",
}

func kustomizeResources(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var k struct {
		Resources []string `json:"resources"`
	}
	if err := yaml.Unmarshal(b, &k); err != nil {
		t.Fatal(err)
	}
	return k.Resources
}

// The install switch: a replacement's CRD is not in the default install,
// only in the config/replace-ack overlay, so an install that does not ask
// for it serves and grants nothing new.
func TestReplacementsAreOptIn(t *testing.T) {
	root := filepath.Join("..", "..")
	got := map[string]string{}
	var files []string
	for _, ty := range registry.Types {
		if ty.ReplacesACK == "" {
			continue
		}
		got[ty.TypeName] = ty.ReplacesACK
		f := ty.Group + "_" + ty.Plural + ".yaml"
		files = append(files, f)
		if _, err := os.Stat(filepath.Join(root, "cloudcontrol/config/crds", f)); err == nil {
			t.Errorf("%s: its CRD is in the default install's directory", ty.TypeName)
		}
		if _, err := os.Stat(filepath.Join(root, "cloudcontrol/config/crds-replacing-ack", f)); err != nil {
			t.Errorf("%s: no CRD in crds-replacing-ack: %v", ty.TypeName, err)
		}
	}
	for k, v := range replacements {
		if got[k] != v {
			t.Errorf("%s replaces %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(replacements) {
		t.Errorf("replacement kinds %v, want %v", got, replacements)
	}
	sort.Strings(files)
	listed := kustomizeResources(t, filepath.Join(root, "cloudcontrol/config/crds-replacing-ack/kustomization.yaml"))
	sort.Strings(listed)
	if !slices.Equal(listed, files) {
		t.Errorf("crds-replacing-ack lists %v, want %v", listed, files)
	}
	for _, r := range kustomizeResources(t, filepath.Join(root, "config/default/kustomization.yaml")) {
		if strings.Contains(r, "replacing-ack") || strings.Contains(r, "replace-ack") {
			t.Errorf("config/default installs %s", r)
		}
	}
	overlay := kustomizeResources(t, filepath.Join(root, "config/replace-ack/kustomization.yaml"))
	want := []string{"../default", "../../cloudcontrol/config/crds-replacing-ack"}
	if !slices.Equal(overlay, want) {
		t.Errorf("config/replace-ack is %v, want %v", overlay, want)
	}
}

// An environment's role holds a replacement's permissions only when the
// kind is named: a role made for "every kind" is not widened by them.
func TestReplacementPermissionsAreNamedOnly(t *testing.T) {
	cfg, _, err := readConfig(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	all := iamTypes(cfg, nil)
	for _, ty := range all {
		if ty.ReplacesACK != "" {
			t.Errorf("%s is in the role made for every kind", ty.TypeName)
		}
	}
	if len(all) != len(cfg.Types)-len(replacements) {
		t.Errorf("every kind is %d types, want %d", len(all), len(cfg.Types)-len(replacements))
	}
	named := iamTypes(cfg, map[string]bool{"AWS::EC2::VPC": true})
	if len(named) != len(cfg.Types) {
		t.Errorf("naming kinds must leave the whole list to filter: %d of %d", len(named), len(cfg.Types))
	}
}

func TestReplacementCRDsProtectAgainstPruning(t *testing.T) {
	for _, ty := range registry.Types {
		if ty.ReplacesACK == "" {
			continue
		}
		t.Run(ty.Kind, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("..", "..", "cloudcontrol", "config", ty.CRDFile()))
			if err != nil {
				t.Fatal(err)
			}
			var crd apiextv1.CustomResourceDefinition
			if err := yaml.Unmarshal(b, &crd); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{
				"argocd.argoproj.io/sync-options":   "Prune=false",
				"kustomize.toolkit.fluxcd.io/prune": "disabled",
			} {
				if got := crd.Annotations[key]; got != want {
					t.Errorf("annotation %s = %q, want %q", key, got, want)
				}
			}
		})
	}
}
