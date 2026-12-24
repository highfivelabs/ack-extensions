// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package registry lists the CloudFormation types this module serves as
// Kubernetes kinds through Cloud Control. The list and the embedded schemas
// are generated (zz_generated.registry.go, schemas/) by
// hack/cloudcontrol-gen from cloudcontrol/types.yaml; this file only loads
// them.
package registry

import (
	"embed"
	"fmt"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

// GroupSuffix is the suffix of every Cloud Control kind's API group,
// <service>.cloudcontrol.aws.hfl.dev (decided 2026-11-09): separate
// from the ACK-generated <service>.aws.hfl.dev, and matched by its own
// Bundt Provider, hfl.aws-cloudcontrol.
const GroupSuffix = "cloudcontrol.aws.hfl.dev"

//go:embed schemas/*.json
var schemaFS embed.FS

// Type is one kind and the CloudFormation type behind it.
type Type struct {
	Group, Version, Kind, Plural string
	TypeName                     string
	SchemaFile                   string
	// Secrets are the write-only properties served as Secret references
	// (property pointers), opted in per field in cloudcontrol/types.yaml.
	Secrets []string
	// Unproven, when set, says why the kind has no end-to-end test on the
	// fake (cloudcontrol/types.yaml); empty: it has one.
	Unproven string
	// NeverDelete, when set, keeps the resource in AWS when its object is
	// deleted: the reconciler never calls DeleteResource for the type
	// (cloudcontrol/types.yaml, for a resource whose delete cannot be
	// undone).
	NeverDelete bool
	// EndsItself, when set, says the resource can end without anyone
	// deleting it (a cluster that stops when idle). One that was made and is
	// gone is then reported and never made again (cloudcontrol/types.yaml).
	EndsItself bool
	// HiddenFixed are the create-only properties AWS never returns and no
	// CRD rule can guard (a free-form value): the reconciler refuses an edit
	// to one, which would otherwise be ignored (crdgen.Report.HiddenFixed).
	HiddenFixed []string
	// Live, when set, says the type is sampled on live runs (liveKinds in
	// cloudcontrol/types.yaml): the sandbox account's role holds its
	// permissions and the sweeper lists it. Every other type is proven on
	// the fakes only.
	Live bool
	// ReplacesACK, when set, names the ACK kind (Kind.group) this kind
	// takes over (cloudcontrol/types.yaml): its CRD is installed only by
	// config/replace-ack.
	ReplacesACK string
	// References are the overlay's reference fields (cloudcontrol/types.yaml
	// `references`): each lets a top-level ID property be given as another
	// object's Kubernetes name instead.
	References []Reference

	once    sync.Once
	schema  *cfn.Schema
	secrets [][]string
	err     error
}

// Reference is one reference field of the overlay (cfn.Reference).
type Reference = cfn.Reference

// CRDFile is the kind's CRD, relative to cloudcontrol/config.
func (t *Type) CRDFile() string {
	dir := "crds"
	if t.ReplacesACK != "" {
		dir = "crds-replacing-ack"
	}
	return dir + "/" + t.Group + "_" + t.Plural + ".yaml"
}

// GVK is the kind's group, version and kind.
func (t *Type) GVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: t.Group, Version: t.Version, Kind: t.Kind}
}

// Schema is the parsed registry schema (embedded at generation).
func (t *Type) Schema() *cfn.Schema {
	t.once.Do(func() {
		b, err := schemaFS.ReadFile(t.SchemaFile)
		if err != nil {
			t.err = err
			return
		}
		if t.schema, t.err = cfn.Parse(b); t.err != nil {
			return
		}
		t.secrets, t.err = t.schema.SecretPaths(t.Secrets)
	})
	if t.err != nil {
		panic(fmt.Sprintf("registry: %s: %v", t.TypeName, t.err))
	}
	return t.schema
}

// SecretPaths are Secrets as CloudFormation property paths
// (cfn.Schema.SecretPaths).
func (t *Type) SecretPaths() [][]string {
	t.Schema()
	return t.secrets
}

// Ref is how a context names the kind: Kind.service (SAMLProvider.iam).
func (t *Type) Ref() string {
	return t.Kind + "." + strings.TrimSuffix(t.Group, "."+GroupSuffix)
}

// ByRef finds a type by Ref.
func ByRef(ref string) *Type {
	for _, t := range Types {
		if t.Ref() == ref {
			return t
		}
	}
	return nil
}

// ByTypeName finds a type by its CloudFormation name.
func ByTypeName(name string) *Type {
	for _, t := range Types {
		if t.TypeName == name {
			return t
		}
	}
	return nil
}
