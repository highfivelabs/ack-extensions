// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package rbac_test checks the shipped ClusterRoles against what the
// managers read of ACK's objects. envtest has no RBAC, so a missing grant is
// a 403 that only a real install shows.
package rbac_test

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"

	ec2 "github.com/aws-controllers-k8s/ec2-controller/apis/v1alpha1"
	elbv2 "github.com/aws-controllers-k8s/elbv2-controller/apis/v1alpha1"
	iam "github.com/aws-controllers-k8s/iam-controller/apis/v1alpha1"
	kms "github.com/aws-controllers-k8s/kms-controller/apis/v1alpha1"
	lambda "github.com/aws-controllers-k8s/lambda-controller/apis/v1alpha1"
	organizations "github.com/aws-controllers-k8s/organizations-controller/apis/v1alpha1"
	rds "github.com/aws-controllers-k8s/rds-controller/apis/v1alpha1"
	wafv2 "github.com/aws-controllers-k8s/wafv2-controller/apis/v1alpha1"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	elasticachemirrors "github.com/highfivelabs/ack-extensions/services/elasticache/pkg/ackmirrors"
	elbv2mirrors "github.com/highfivelabs/ack-extensions/services/elbv2/pkg/ackmirrors"
)

const (
	repo      = "../.."
	ackSuffix = ".services.k8s.aws"
	// ackCore is ACK's own group for what every controller has.
	ackCore = "services.k8s.aws"
)

const ackModule = "github.com/aws-controllers-k8s/"

// read is one thing a manager reads: the role it runs under, and what of.
type read struct {
	role, group, kind, verb, where string
}

// ackSchemes are the Go types the services read ACK's objects as, by import
// path: each ACK controller's API module, and our own mirrors of the types a
// module does not give us. A service importing one that is not here fails the
// test.
var ackSchemes = map[string]func(*runtime.Scheme) error{
	ackModule + "ec2-controller/apis/v1alpha1":                                   ec2.AddToScheme,
	ackModule + "elbv2-controller/apis/v1alpha1":                                 elbv2.AddToScheme,
	ackModule + "iam-controller/apis/v1alpha1":                                   iam.AddToScheme,
	ackModule + "kms-controller/apis/v1alpha1":                                   kms.AddToScheme,
	ackModule + "lambda-controller/apis/v1alpha1":                                lambda.AddToScheme,
	ackModule + "organizations-controller/apis/v1alpha1":                         organizations.AddToScheme,
	ackModule + "rds-controller/apis/v1alpha1":                                   rds.AddToScheme,
	ackModule + "wafv2-controller/apis/v1alpha1":                                 wafv2.AddToScheme,
	"github.com/highfivelabs/ack-extensions/services/elbv2/pkg/ackmirrors":       elbv2mirrors.AddToScheme,
	"github.com/highfivelabs/ack-extensions/services/elasticache/pkg/ackmirrors": elasticachemirrors.AddToScheme,
}

// literalGVK is a kind of ACK's named in the source, to be read unstructured.
var literalGVK = regexp.MustCompile(`Group:\s*"((?:[a-z0-9]+\.)?services\.k8s\.aws)"[^}]*?Kind:\s*"(\w+)"`)

// serviceReads is what services/<name> may read of ACK's: every ACK kind its
// code mentions, as a Go type or by group and kind. A kind it watches, and
// any kind an extension of ACK's own kinds (pkg/extend) names, is listed and
// watched too.
func serviceReads(t *testing.T) []read {
	t.Helper()
	var reads []read
	err := filepath.WalkDir(filepath.Join(repo, "services"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(repo, path)
		rel = filepath.ToSlash(rel)
		role := "ack-extensions-" + strings.Split(rel, "/")[1] + "-manager"
		add := func(group, kind, where string, watched bool) {
			verbs := []string{"get"}
			if watched || strings.Contains(rel, "/pkg/extend/") {
				verbs = []string{"get", "list", "watch"}
			}
			for _, verb := range verbs {
				reads = append(reads, read{role, group, kind, verb, where})
			}
		}

		aliases := map[string]*runtime.Scheme{}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			register, ok := ackSchemes[p]
			if !ok {
				if strings.HasPrefix(p, ackModule) && strings.Contains(p, "-controller/apis/") || strings.HasSuffix(p, "/ackmirrors") {
					t.Errorf("%s imports %s, which ackSchemes does not have", rel, p)
				}
				continue
			}
			s := runtime.NewScheme()
			if err := register(s); err != nil {
				return err
			}
			name := filepath.Base(p)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			aliases[name] = s
		}
		// kindOf is the ACK kind an expression &pkg.Kind{} or pkg.Kind names.
		kindOf := func(e ast.Expr) (group, kind string, ok bool) {
			if u, isAddr := e.(*ast.UnaryExpr); isAddr {
				e = u.X
			}
			if lit, isLit := e.(*ast.CompositeLit); isLit {
				e = lit.Type
			}
			sel, isSel := e.(*ast.SelectorExpr)
			if !isSel {
				return "", "", false
			}
			pkg, isIdent := sel.X.(*ast.Ident)
			if !isIdent || aliases[pkg.Name] == nil {
				return "", "", false
			}
			for gvk := range aliases[pkg.Name].AllKnownTypes() {
				if gvk.Kind == sel.Sel.Name && strings.HasSuffix(gvk.Group, ackSuffix) {
					return gvk.Group, gvk.Kind, true
				}
			}
			return "", "", false
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if group, kind, ok := kindOf(n); ok {
					where := fset.Position(n.Pos()).String()
					if item, isList := strings.CutSuffix(kind, "List"); isList {
						reads = append(reads, read{role, group, item, "list", where})
					} else {
						add(group, kind, where, false)
					}
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if ok && (sel.Sel.Name == "For" || sel.Sel.Name == "Watches") && len(n.Args) > 0 {
					if group, kind, ok := kindOf(n.Args[0]); ok {
						add(group, kind, fset.Position(n.Pos()).String(), true)
					}
				}
			}
			return true
		})
		for _, m := range literalGVK.FindAllStringSubmatch(string(src), -1) {
			add(m[1], m[2], rel, false)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return reads
}

// cloudControlReads is what the Cloud Control manager reads of ACK's: the
// objects its kinds' references name, and the kinds it lists to leave alone
// what ACK already owns.
func cloudControlReads() []read {
	var reads []read
	for _, kind := range registry.Types {
		for _, ref := range kind.References {
			if gvk := ref.GVK(); strings.HasSuffix(gvk.Group, ackSuffix) {
				reads = append(reads, read{"ack-extensions-cloudcontrol-manager", gvk.Group, gvk.Kind, "get", kind.Kind + " " + ref.RefField})
			}
		}
		if kind.ReplacesACK != "" {
			gk := schema.ParseGroupKind(kind.ReplacesACK)
			reads = append(reads, read{"ack-extensions-cloudcontrol-ack-owners", gk.Group, gk.Kind, "list", kind.Kind + " replaces it"})
		}
	}
	return reads
}

// roles is every ClusterRole and Role we ship for our own service accounts, by name.
// config/ack-controllers holds ACK's roles for ACK's own controllers.
func roles(t *testing.T) map[string]rbacv1.ClusterRole {
	t.Helper()
	out := map[string]rbacv1.ClusterRole{}
	for _, dir := range []string{"config/rbac", "cloudcontrol/config/rbac", "config/operator"} {
		files, err := filepath.Glob(filepath.Join(repo, dir, "*.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
			for {
				var r rbacv1.ClusterRole
				err := dec.Decode(&r)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("%s: %v", file, err)
				}
				// A Role is kept under its own name, so its writes are checked too.
				switch r.Kind {
				case "ClusterRole":
					out[r.Name] = r
				case "Role":
					out["Role "+r.Name] = r
				}
			}
		}
	}
	return out
}

// plural is a kind's resource name, as ACK's CRDs spell it.
func plural(kind string) string {
	k := strings.ToLower(kind)
	switch {
	case strings.HasSuffix(k, "y") && !strings.ContainsAny(k[len(k)-2:len(k)-1], "aeiou"):
		return strings.TrimSuffix(k, "y") + "ies"
	case strings.HasSuffix(k, "s"):
		return k + "es"
	}
	return k + "s"
}

// Every ACK object a manager reads is one its role lets it read.
func TestManagersReadEveryACKKindTheyReference(t *testing.T) {
	shipped := roles(t)
	reads := append(serviceReads(t), cloudControlReads()...)
	if len(reads) == 0 {
		t.Fatal("found no reads of ACK's objects")
	}
	for _, r := range reads {
		resource := plural(r.kind)
		if !slices.ContainsFunc(shipped[r.role].Rules, func(rule rbacv1.PolicyRule) bool {
			return len(rule.ResourceNames) == 0 && slices.Contains(rule.APIGroups, r.group) && slices.Contains(rule.Verbs, r.verb) && slices.Contains(rule.Resources, resource)
		}) {
			t.Errorf("ClusterRole %s cannot %s %s.%s (%s)", r.role, r.verb, resource, r.group, r.where)
		}
	}
}

// No role writes anything of ACK's controllers, or names a whole group or
// every resource of one. Two exceptions: ACK's core group, whose FieldExport
// and IAMRoleSelector each ACK-built manager reconciles itself; and the S3
// manager, which patches ACK's own Bucket (services/s3/pkg/extend/bucket).
func TestRolesNeverWriteACKKinds(t *testing.T) {
	own := []string{"fieldexports", "fieldexports/status", "iamroleselectors", "iamroleselectors/status"}
	for name, role := range roles(t) {
		for _, rule := range role.Rules {
			if !slices.ContainsFunc(rule.APIGroups, func(g string) bool {
				return g == "*" || g == ackCore || strings.HasSuffix(g, ackSuffix)
			}) {
				continue
			}
			manager := strings.HasSuffix(name, "-manager")
			if manager && !slices.Contains(rule.Verbs, "*") && slices.Equal(rule.APIGroups, []string{ackCore}) && !slices.ContainsFunc(rule.Resources, func(r string) bool { return !slices.Contains(own, r) }) {
				continue
			}
			if slices.Contains(rule.APIGroups, "*") || slices.Contains(rule.Resources, "*") {
				t.Errorf("ClusterRole %s names every group or resource: %v %v", name, rule.APIGroups, rule.Resources)
			}
			bucket := name == "ack-extensions-s3-manager" &&
				slices.Equal(rule.APIGroups, []string{"s3" + ackSuffix}) && slices.Equal(rule.Resources, []string{"buckets"})
			for _, verb := range rule.Verbs {
				if reads := []string{"get", "list", "watch"}; !slices.Contains(reads, verb) && (!bucket || verb != "patch" && verb != "update") {
					t.Errorf("ClusterRole %s grants %s on %v %v: ACK's kinds are only read", name, verb, rule.APIGroups, rule.Resources)
				}
			}
		}
	}
}
