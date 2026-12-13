// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Command ack-immutable marks ACK spec fields that CloudFormation lists in
// createOnlyProperties as `is_immutable` in a pinned controller's
// generator.yaml, and adds the CRD rule the generator emits for it
// (`self == oldSelf`) to the controller's CRDs. It edits a checkout of the
// controller in place; hack/ack-immutable.sh turns the edit into a patch.
//
//	go run ./hack/ack-immutable -zip SCHEMAS -service rds -dir CHECKOUT -report FILE -fields FIELDS
//	go run ./hack/ack-immutable -fields FIELDS -policy config/admission/create-only.yaml
//
// The second form writes the install's admission policies (policy.go) from
// the fields every run of the first gathered.
//
// conditionalCreateOnlyProperties are reported and never marked: whether
// they change in place depends on the values.
package main

import (
	"archive/zip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

const (
	celRule    = "self == oldSelf"
	celMessage = "Value is immutable once set"
)

// cfnService names the CloudFormation service of an ACK service where they
// differ.
var cfnService = map[string]string{
	"eventbridge": "events",
	"s3control":   "s3",
}

// cfnKind names the CloudFormation resource of an ACK kind where they
// differ ("<service>.<Kind>").
var cfnKind = map[string]string{
	"ec2.ElasticIPAddress": "EIP",
	"iam.Policy":           "ManagedPolicy",
}

// fieldName maps a create-only property whose ACK field has another name
// ("<service>.<Kind>.<CloudFormation path>").
var fieldName = map[string]string{
	"ec2.SecurityGroup.GroupName":        "name",
	"ec2.SecurityGroup.GroupDescription": "description",
	"iam.Policy.ManagedPolicyName":       "name",
}

// rewritten is why an object, or a list of objects, is not marked where the
// controller writes it back from AWS's answer.
const rewritten = "the controller writes it back into the spec from AWS's answer, which may add to it or reorder it, and the rule would refuse that"

// excluded holds create-only properties that must not be marked, with the
// reason. Each was reviewed by hand.
var excluded = map[string]string{
	"ec2.VPC.CidrBlock":                                     "ACK's `cidrBlocks` also holds secondary blocks, which are added and removed in place",
	"ec2.TransitGatewayVPCAttachment.SubnetIds":             "the controller adds and removes subnets in place (`ModifyTransitGatewayVpcAttachment`)",
	"ec2.VPCEndpoint.DnsOptions/PrivateDnsPreference":       "the controller changes it in place for endpoint types that allow it (`customUpdateVPCEndpoint`)",
	"ec2.VPCEndpoint.DnsOptions/PrivateDnsSpecifiedDomains": "the controller changes it in place for endpoint types that allow it (`customUpdateVPCEndpoint`)",
	"ec2.FlowLog.DestinationOptions":                        rewritten,
	"ec2.Instance.CpuOptions":                               rewritten,
	"ec2.Instance.LaunchTemplate":                           rewritten,
	"ec2.Instance.NetworkInterfaces":                        rewritten,
	"eks.Capability.Configuration/ArgoCd/AwsIdc":            rewritten,
	"eks.Cluster.OutpostConfig":                             rewritten,
	"eks.FargateProfile.Selectors":                          rewritten,
	"lambda.EventSourceMapping.SelfManagedEventSource":      rewritten,
	"ecr.PullThroughCacheRule.CredentialArn":                "the controller changes it in place (`UpdatePullThroughCacheRule`)",
	"ecr.PullThroughCacheRule.CustomRoleArn":                "the controller changes it in place (`UpdatePullThroughCacheRule`)",
	"ecr.Repository.EncryptionConfiguration":                "its `encryptionType` is marked; a rule on the whole object would refuse the key ARN the controller writes into `kmsKey`",
	"ecr.Repository.EncryptionConfiguration/KmsKey":         "AWS answers with the key's ARN and the controller writes it back into the spec, which the rule would refuse",
	"eks.Cluster.EncryptionConfig":                          "it can be added to a cluster once (`AssociateEncryptionConfig`); the controller refuses other changes as terminal",
	"lambda.Version.ProvisionedConcurrencyConfig":           "the controller changes it in place (`updateProvisionedConcurrency`)",
	"lambda.LayerVersion.CompatibleArchitectures":           "ACK applies a change by publishing a new layer version",
	"lambda.LayerVersion.CompatibleRuntimes":                "ACK applies a change by publishing a new layer version",
	"lambda.LayerVersion.Content":                           "ACK applies a change by publishing a new layer version",
	"lambda.LayerVersion.Description":                       "ACK applies a change by publishing a new layer version",
	"lambda.LayerVersion.LayerName":                         "ACK applies a change by publishing a new layer version",
	"lambda.LayerVersion.LicenseInfo":                       "ACK applies a change by publishing a new layer version",
	"rds.DBCluster.EngineMode":                              "`ModifyDBCluster` changes it (Serverless v1 to provisioned)",
	"rds.DBCluster.KmsKeyId":                                "AWS answers with the key's ARN and the controller writes it back into the spec, which the rule would refuse",
	"rds.DBInstance.DBSubnetGroupName":                      "`ModifyDBInstance` moves an instance to another VPC's subnet group",
	"rds.DBInstance.KmsKeyId":                               "AWS answers with the key's ARN and the controller writes it back into the spec, which the rule would refuse",
}

// caseless holds the names AWS compares without regard to case and may
// answer in another one. The controller writes the answer back into the spec,
// and the user applies their own spelling again, so their rule compares
// lower-cased values. The generator cannot emit such a rule, so these are
// marked in the CRDs only, not in generator.yaml.
var caseless = map[string]bool{
	"rds.DBCluster.DBClusterIdentifier":                       true,
	"rds.DBCluster.DBSubnetGroupName":                         true,
	"rds.DBCluster.SourceDBClusterIdentifier":                 true,
	"rds.DBClusterEndpoint.DBClusterEndpointIdentifier":       true,
	"rds.DBClusterEndpoint.DBClusterIdentifier":               true,
	"rds.DBClusterParameterGroup.DBClusterParameterGroupName": true,
	"rds.DBInstance.DBClusterIdentifier":                      true,
	"rds.DBInstance.DBInstanceIdentifier":                     true,
	"rds.DBInstance.DBName":                                   true,
	"rds.DBParameterGroup.DBParameterGroupName":               true,
	"rds.DBSnapshot.DBInstanceIdentifier":                     true,
	"rds.DBSnapshot.DBSnapshotIdentifier":                     true,
	"rds.DBSubnetGroup.DBSubnetGroupName":                     true,
	"rds.GlobalCluster.GlobalClusterIdentifier":               true,
	"rds.GlobalCluster.SourceDBClusterIdentifier":             true,
}

const caselessRule = "self.lowerAscii() == oldSelf.lowerAscii()"

type row struct{ Service, Kind, Property, Field, Result string }

func main() {
	zipPath := flag.String("zip", "docs/coverage/inputs/CloudformationSchema.zip", "CloudFormation schemas")
	service := flag.String("service", "", "ACK service")
	dir := flag.String("dir", "", "checkout of <service>-controller at the pin")
	report := flag.String("report", "", "append the mapping table's rows to this file")
	fields := flag.String("fields", "", "append the fields the admission policies keep to this file")
	policy := flag.String("policy", "", "write the admission policies of -fields here, and do nothing else")
	flag.Parse()
	if *policy != "" {
		if err := render(*fields, *policy); err != nil {
			fmt.Fprintln(os.Stderr, "ack-immutable:", err)
			os.Exit(1)
		}
		return
	}
	rows, keep, err := run(*zipPath, *service, *dir)
	if err == nil && *fields != "" {
		err = appendGuarded(*fields, keep)
	}
	if err == nil && *report != "" {
		err = appendRows(*report, rows)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ack-immutable:", err)
		os.Exit(1)
	}
}

func appendRows(path string, rows []row) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(f, "| %s | %s | `%s` | %s | %s |\n", r.Service, r.Kind, r.Property, code(r.Field), r.Result); err != nil {
			return err
		}
	}
	return f.Close()
}

func code(s string) string {
	if s == "" {
		return ""
	}
	return "`" + s + "`"
}

func norm(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, strings.ToLower(s))
}

func schemas(path string) (map[string]*cfn.Schema, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = z.Close() }()
	out := map[string]*cfn.Schema{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			return nil, err
		}
		var s struct {
			TypeName             string   `json:"typeName"`
			CreateOnly           []string `json:"createOnlyProperties"`
			ConditionalCreateOne []string `json:"conditionalCreateOnlyProperties"`
		}
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
		// The conditional ones are kept apart with a "?" prefix.
		c := &cfn.Schema{TypeName: s.TypeName, CreateOnlyProperties: s.CreateOnly}
		for _, p := range s.ConditionalCreateOne {
			c.CreateOnlyProperties = append(c.CreateOnlyProperties, "?"+p)
		}
		out[strings.ToLower(s.TypeName)] = c
	}
	return out, nil
}

// lookup returns a mapping's value node and key node.
func lookup(m *yaml.Node, key string, fold bool) (k, v *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key || (fold && strings.EqualFold(m.Content[i].Value, key)) {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

func path(m *yaml.Node, keys ...string) *yaml.Node {
	for _, k := range keys {
		_, m = lookup(m, k, false)
	}
	return m
}

func parse(file string) (*yaml.Node, []string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", file, err)
	}
	if len(doc.Content) == 0 {
		return nil, nil, fmt.Errorf("%s: empty", file)
	}
	return doc.Content[0], strings.SplitAfter(string(b), "\n"), nil
}

// insert puts text after line (1-based; 0 is the top).
func insert(lines []string, line int, text ...string) []string {
	out := append([]string{}, lines[:line]...)
	for _, t := range text {
		out = append(out, t+"\n")
	}
	return append(out, lines[line:]...)
}

type crd struct {
	kind, group, plural string
	files               []string
	spec                *yaml.Node
}

func crds(dir, service string) ([]*crd, error) {
	byKind := map[string]*crd{}
	for _, sub := range []string{"config/crd/bases", "helm/crds"} {
		files, err := filepath.Glob(filepath.Join(dir, sub, service+".services.k8s.aws_*.yaml"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			root, _, err := parse(f)
			if err != nil {
				return nil, err
			}
			kind := path(root, "spec", "names", "kind").Value
			versions := path(root, "spec", "versions")
			if len(versions.Content) != 1 {
				return nil, fmt.Errorf("%s: %d versions, want 1", f, len(versions.Content))
			}
			c := byKind[kind]
			if c == nil {
				c = &crd{kind: kind, group: path(root, "spec", "group").Value, plural: path(root, "spec", "names", "plural").Value,
					spec: path(versions.Content[0], "schema", "openAPIV3Schema", "properties", "spec")}
				byKind[kind] = c
			}
			c.files = append(c.files, f)
		}
	}
	var out []*crd
	for _, c := range byKind {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].kind < out[j].kind })
	return out, nil
}

// field walks a spec schema along CloudFormation names and returns the CRD
// field names, and whether the field already carries the rule.
func field(spec *yaml.Node, kind string, segs []string) (names []string, marked, ok bool) {
	node := spec
	for _, seg := range segs {
		props := path(node, "properties")
		if props == nil {
			return nil, false, false
		}
		found := false
		for _, want := range []string{seg, strings.Replace(seg, kind, "", 1)} {
			for i := 0; i+1 < len(props.Content); i += 2 {
				if norm(props.Content[i].Value) == norm(want) {
					names, node, found = append(names, props.Content[i].Value), props.Content[i+1], true
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			return nil, false, false
		}
	}
	if v := path(node, "x-kubernetes-validations"); v != nil {
		for _, rule := range v.Content {
			if r := path(rule, "rule"); r != nil && r.Value == celRule {
				marked = true
			}
		}
	}
	return names, marked, true
}

// addRule inserts the CEL rule under a field of one CRD file.
func addRule(file string, names []string, rule string) error {
	root, lines, err := parse(file)
	if err != nil {
		return err
	}
	node := path(path(root, "spec", "versions").Content[0], "schema", "openAPIV3Schema", "properties", "spec")
	var key *yaml.Node
	for _, n := range names {
		key, node = lookup(path(node, "properties"), n, false)
		if key == nil {
			return fmt.Errorf("%s: no spec field %s", file, strings.Join(names, "."))
		}
	}
	if k, _ := lookup(node, "x-kubernetes-validations", false); k != nil {
		return fmt.Errorf("%s: %s already has validations", file, strings.Join(names, "."))
	}
	// Keys are written in order in these files: the block goes at the end
	// of the field's own keys, which is just before its next sibling.
	indent := strings.Repeat(" ", node.Content[0].Column-1)
	end := key.Line
	for end < len(lines) {
		l := strings.TrimRight(lines[end], "\n")
		if l != "" && len(l)-len(strings.TrimLeft(l, " ")) < len(indent) {
			break
		}
		end++
	}
	lines = insert(lines, end,
		indent+"x-kubernetes-validations:",
		indent+"- message: "+celMessage,
		indent+"  rule: "+rule)
	return os.WriteFile(file, []byte(strings.Join(lines, "")), 0o600)
}

// goName is the Go field path of a CRD field path, read from the API types:
// generator.yaml names fields as the Go types do.
func goName(dir string, kind string, names []string) (string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "apis", "v1alpha1", "*.go"))
	if err != nil {
		return "", err
	}
	var all strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		all.Write(b)
	}
	typ, out := kind+"Spec", []string{}
	for _, n := range names {
		body := regexp.MustCompile(`(?ms)^type ` + regexp.QuoteMeta(typ) + ` struct \{(.*?)^\}`).FindStringSubmatch(all.String())
		if body == nil {
			return "", fmt.Errorf("%s: no Go type %s", dir, typ)
		}
		m := regexp.MustCompile(`(?m)^\s+(\w+)\s+\*?(?:\[\])?\*?(\w+)[^\n]*json:"` + regexp.QuoteMeta(n) + `[,"]`).FindStringSubmatch(body[1])
		if m == nil {
			return "", fmt.Errorf("%s: no field %q in %s", dir, n, typ)
		}
		out, typ = append(out, m[1]), m[2]
	}
	return strings.Join(out, "."), nil
}

// sdkName is the AWS API's name of a kind ("NatGateway" for NATGateway), by
// which generator.yaml keys its resources: read from the calls the generated
// sdk.go makes. The kind itself where no call names it.
func sdkName(dir, kind string) string {
	files, _ := filepath.Glob(filepath.Join(dir, "pkg", "resource", "*", "sdk.go"))
	call := regexp.MustCompile(`(?i)sdkapi\.(?:Create|Put|Allocate|Publish|Register|Run)(` + regexp.QuoteMeta(kind) + `)\(`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if m := call.FindSubmatch(b); m != nil {
			return string(m[1])
		}
	}
	return kind
}

// mark sets is_immutable for a field in generator.yaml, adding the entries
// it needs and nothing else.
func mark(file, kind, name string) error {
	root, lines, err := parse(file)
	if err != nil {
		return err
	}
	pad := func(n *yaml.Node) string { return strings.Repeat(" ", n.Column-1) }
	_, resources := lookup(root, "resources", false)
	if resources == nil {
		lines = append(lines, "resources:\n", "  "+kind+":\n", "    fields:\n", "      "+name+":\n", "        is_immutable: true\n")
		return os.WriteFile(file, []byte(strings.Join(lines, "")), 0o600)
	}
	rk, res := lookup(resources, kind, true)
	switch rk {
	case nil:
		p := pad(resources.Content[0])
		k, _ := lookup(root, "resources", false)
		lines = insert(lines, k.Line, p+kind+":", p+"  fields:", p+"    "+name+":", p+"      is_immutable: true")
	default:
		fk, fields := lookup(res, "fields", false)
		if fk == nil {
			p := pad(res.Content[0])
			lines = insert(lines, rk.Line, p+"fields:", p+"  "+name+":", p+"    is_immutable: true")
			break
		}
		nk, f := lookup(fields, name, true)
		switch {
		case nk == nil:
			p := pad(fields.Content[0])
			lines = insert(lines, fk.Line, p+name+":", p+"  is_immutable: true")
		case f.Kind == yaml.MappingNode && f.Style&yaml.FlowStyle == 0 && len(f.Content) > 0:
			if k, _ := lookup(f, "is_immutable", false); k != nil {
				return nil
			}
			lines = insert(lines, nk.Line, pad(f.Content[0])+"is_immutable: true")
		default:
			return fmt.Errorf("%s: %s.%s: an entry this tool cannot edit", file, kind, name)
		}
	}
	out := strings.Join(lines, "")
	var check yaml.Node
	if err := yaml.Unmarshal([]byte(out), &check); err != nil {
		return fmt.Errorf("%s: after marking %s.%s: %w", file, kind, name, err)
	}
	return os.WriteFile(file, []byte(out), 0o600)
}

func run(zipPath, service, dir string) ([]row, []guarded, error) {
	if service == "" || dir == "" {
		return nil, nil, fmt.Errorf("-service and -dir are required")
	}
	all, err := schemas(zipPath)
	if err != nil {
		return nil, nil, err
	}
	kinds, err := crds(dir, service)
	if err != nil {
		return nil, nil, err
	}
	if len(kinds) == 0 {
		return nil, nil, fmt.Errorf("no CRDs in %s", dir)
	}
	// Read before any CRD file is edited.
	keep, err := unappliable(service, kinds)
	if err != nil {
		return nil, nil, err
	}
	svc := service
	if s := cfnService[service]; s != "" {
		svc = s
	}
	var rows []row
	for _, c := range kinds {
		name := c.kind
		if n := cfnKind[service+"."+c.kind]; n != "" {
			name = n
		}
		s := all[strings.ToLower("AWS::"+svc+"::"+name)]
		if s == nil {
			rows = append(rows, row{service, c.kind, "-", "", "no CloudFormation type: not classified"})
			continue
		}
		props := append([]string{}, s.CreateOnlyProperties...)
		sort.Strings(props)
		for _, ptr := range props {
			conditional := strings.HasPrefix(ptr, "?")
			p := strings.TrimPrefix(strings.TrimPrefix(ptr, "?"), "/properties/")
			key := service + "." + c.kind + "." + p
			r := row{Service: service, Kind: c.kind, Property: p}
			segs := strings.Split(p, "/")
			if to := fieldName[key]; to != "" {
				segs = strings.Split(to, ".")
			}
			names, marked, ok := field(c.spec, c.kind, segs)
			r.Field = strings.Join(names, ".")
			reason, skip := excluded[key]
			switch {
			case conditional:
				r.Result = "conditional: not marked"
			case !ok:
				r.Result = "no spec field"
			case marked:
				r.Result = "already marked upstream"
			case skip && reason != "":
				r.Result = "excluded: " + reason
			default:
				rule := celRule
				r.Result = "marked"
				if caseless[key] {
					rule, r.Result = caselessRule, "marked in the CRD only: AWS may answer it in any case"
				} else {
					goPath, err := goName(dir, c.kind, names)
					if err != nil {
						return nil, nil, err
					}
					if err := mark(filepath.Join(dir, "generator.yaml"), sdkName(dir, c.kind), goPath); err != nil {
						return nil, nil, err
					}
				}
				for _, f := range c.files {
					if err := addRule(f, names, rule); err != nil {
						return nil, nil, err
					}
				}
				keep = append(keep, c.guard(names, rule == caselessRule))
			}
			rows = append(rows, r)
		}
	}
	return rows, keep, nil
}
