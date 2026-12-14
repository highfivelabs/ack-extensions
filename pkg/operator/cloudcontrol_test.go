// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package operator

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	ccv1alpha1 "github.com/highfivelabs/ack-extensions/cloudcontrol/apis/v1alpha1"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
)

const (
	envRole = "arn:aws:iam::111122223333:role/team-a-prod-cloudcontrol"
	sysNS   = "ack-extensions-system"
)

var envManager = ccv1alpha1.ManagerName("team-a-prod")

func repoRoot(t *testing.T) string {
	_, f, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(f), "..", "..")
}

// startCCEnv is envtest with CloudControlContext's CRD and the Cloud
// Control kinds' CRDs and ClusterRole, as config/default installs them.
func startCCEnv(t *testing.T) client.Client {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run through task test")
	}
	root := repoRoot(t)
	te := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join(root, "cloudcontrol/config/context"), filepath.Join(root, "cloudcontrol/config/crds")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := te.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = te.Stop() })
	sch := k8sruntime.NewScheme()
	_ = scheme.AddToScheme(sch)
	_ = ccv1alpha1.AddToScheme(sch)
	c, err := client.New(cfg, client.Options{Scheme: sch})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, name := range []string{"role.yaml", "ack-owners-role.yaml"} {
		role := readClusterRole(t, filepath.Join(root, "cloudcontrol/config/rbac", name))
		if err := c.Create(ctx, role); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"team-a-prod", "team-b-prod", sysNS} {
		if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n}}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func ccContext(ns string, kinds ...string) *ccv1alpha1.CloudControlContext {
	return &ccv1alpha1.CloudControlContext{
		ObjectMeta: metav1.ObjectMeta{Name: ccv1alpha1.ContextName, Namespace: ns},
		Spec:       ccv1alpha1.CloudControlContextSpec{RoleARN: envRole, Region: "us-west-2", Kinds: kinds},
	}
}

// can asks the API server whether a ServiceAccount of the operator's
// namespace may do verb on resource in ns.
func can(t *testing.T, c client.Client, sa, verb, group, resource, ns string) bool {
	t.Helper()
	sar := &authv1.SubjectAccessReview{Spec: authv1.SubjectAccessReviewSpec{
		User:   "system:serviceaccount:" + sysNS + ":" + sa,
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + sysNS, "system:authenticated"},
		ResourceAttributes: &authv1.ResourceAttributes{
			Namespace: ns, Verb: verb, Group: group, Resource: resource,
		},
	}}
	if err := c.Create(context.Background(), sar); err != nil {
		t.Fatal(err)
	}
	return sar.Status.Allowed
}

func TestCloudControlContext(t *testing.T) {
	c := startCCEnv(t)
	ctx := context.Background()
	fake, err := NewFakeAWS("http://moto.fake-aws.svc.cluster.local:5000", "10.96.0.1")
	if err != nil {
		t.Fatal(err)
	}
	r := &ContextReconciler{
		Client: c, Namespace: sysNS, Image: "example.test/cloudcontrol-manager:dev",
		FakeAWS: fake,
	}
	key := types.NamespacedName{Namespace: "team-a-prod", Name: ccv1alpha1.ContextName}
	pass := func(t *testing.T) {
		t.Helper()
		if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	getCC := func(t *testing.T) *ccv1alpha1.CloudControlContext {
		t.Helper()
		var cc ccv1alpha1.CloudControlContext
		if err := c.Get(ctx, key, &cc); err != nil {
			t.Fatal(err)
		}
		return &cc
	}

	t.Run("one per namespace, named cloudcontrol", func(t *testing.T) {
		bad := ccContext("team-a-prod")
		bad.Name = "other"
		err := c.Create(ctx, bad)
		if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "must be named cloudcontrol") {
			t.Fatalf("a context named %q: %v, want a refusal", bad.Name, err)
		}
		bad = ccContext("team-a-prod")
		bad.Spec.RoleARN = "arn:aws:iam::not-an-account:role/x"
		if err := c.Create(ctx, bad); !apierrors.IsInvalid(err) {
			t.Fatalf("a malformed role ARN: %v, want a refusal", err)
		}
	})

	t.Run("an unknown kind is reported, nothing is made", func(t *testing.T) {
		if err := c.Create(ctx, ccContext("team-a-prod", "SAMLProvider.iam", "Nope.iam")); err != nil {
			t.Fatal(err)
		}
		pass(t)
		cond := meta.FindStatusCondition(getCC(t).Status.Conditions, "Ready")
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != reasonUnknownKinds || !strings.Contains(cond.Message, "Nope.iam") {
			t.Fatalf("Ready condition %+v", cond)
		}
		var deps appsv1.DeploymentList
		if err := c.List(ctx, &deps, client.MatchingLabels{LabelComponent: componentCC}); err != nil || len(deps.Items) != 0 {
			t.Fatalf("made %d Deployments for a context with an unknown kind (%v)", len(deps.Items), err)
		}
	})

	t.Run("the environment's manager and ServiceAccount in the operator's namespace, its binding in the environment", func(t *testing.T) {
		cc := getCC(t)
		cc.Spec.Kinds = []string{"SAMLProvider.iam", "Detector.guardduty"}
		cc.Spec.DeletionPolicy = "retain"
		if err := c.Update(ctx, cc); err != nil {
			t.Fatal(err)
		}
		pass(t)

		if !slices.Contains(getCC(t).Finalizers, FinalizerContext) {
			t.Errorf("no finalizer on the context: %v", getCC(t).Finalizers)
		}
		var sa corev1.ServiceAccount
		if err := c.Get(ctx, types.NamespacedName{Namespace: sysNS, Name: envManager}, &sa); err != nil {
			t.Fatal(err)
		}
		for k := range sa.Annotations {
			if strings.HasPrefix(k, "eks.amazonaws.com/") {
				t.Errorf("an IRSA annotation %s: identity is EKS Pod Identity, not IRSA", k)
			}
		}
		if sa.Annotations[annotationRoleARN] != envRole {
			t.Errorf("ServiceAccount annotations %v", sa.Annotations)
		}

		var rb rbacv1.RoleBinding
		if err := c.Get(ctx, types.NamespacedName{Namespace: "team-a-prod", Name: CloudControlManager}, &rb); err != nil {
			t.Fatal(err)
		}
		if rb.RoleRef.Kind != "ClusterRole" || rb.RoleRef.Name != CloudControlManager || len(rb.Subjects) != 1 || rb.Subjects[0].Name != envManager || rb.Subjects[0].Namespace != sysNS {
			t.Errorf("RoleBinding %+v", rb)
		}

		var dep appsv1.Deployment
		if err := c.Get(ctx, types.NamespacedName{Namespace: sysNS, Name: envManager}, &dep); err != nil {
			t.Fatal(err)
		}
		pod := dep.Spec.Template.Spec
		if pod.ServiceAccountName != envManager {
			t.Errorf("runs as %q", pod.ServiceAccountName)
		}
		args := pod.Containers[0].Args
		for _, want := range []string{
			"--watch-namespace=team-a-prod", "--aws-region=us-west-2", "--deletion-policy=retain",
			"--leader-election-namespace=team-a-prod", "--enable-carm=false",
			"--cloudcontrol-kinds=Detector.guardduty,SAMLProvider.iam",
			"--aws-endpoint-url=http://moto.fake-aws.svc.cluster.local:5000",
			"--aws-identity-endpoint-url=http://moto.fake-aws.svc.cluster.local:5000",
		} {
			if !slices.Contains(args, want) {
				t.Errorf("args lack %s: %v", want, args)
			}
		}
		if pod.Containers[0].Image != r.Image {
			t.Errorf("image %s", pod.Containers[0].Image)
		}
		if len(rb.OwnerReferences) != 1 || rb.OwnerReferences[0].Kind != "CloudControlContext" {
			t.Errorf("the RoleBinding is not owned by the context: %v", rb.OwnerReferences)
		}
		for _, o := range []metav1.Object{&sa, &rb, &dep} {
			if o.GetLabels()[LabelComponent] != componentCC || o.GetLabels()[LabelEnvironment] != "team-a-prod" {
				t.Errorf("%s labels %v", o.GetName(), o.GetLabels())
			}
		}

		st := getCC(t).Status
		if st.PodIdentityAssociation == nil || *st.PodIdentityAssociation != (ccv1alpha1.PodIdentityAssociation{Namespace: sysNS, ServiceAccount: envManager, RoleARN: envRole}) {
			t.Errorf("status.podIdentityAssociation %+v", st.PodIdentityAssociation)
		}
		if !slices.Equal(st.Kinds, []string{"Detector.guardduty", "SAMLProvider.iam"}) {
			t.Errorf("status.kinds %v", st.Kinds)
		}
		// No pods run on envtest, so the manager is never available here.
		if cond := meta.FindStatusCondition(st.Conditions, "Ready"); cond == nil || cond.Reason != "RollingOut" {
			t.Errorf("Ready %+v", cond)
		}
	})

	t.Run("its Kubernetes rights hold in its namespace only", func(t *testing.T) {
		for _, tc := range []struct {
			verb, group, resource, ns string
			want                      bool
		}{
			{"create", "iam.cloudcontrol.aws.hfl.dev", "samlproviders", "team-a-prod", true},
			{"patch", "guardduty.cloudcontrol.aws.hfl.dev", "detectors/status", "team-a-prod", true},
			{"get", "", "secrets", "team-a-prod", true},
			{"create", "coordination.k8s.io", "leases", "team-a-prod", true},
			{"create", "iam.cloudcontrol.aws.hfl.dev", "samlproviders", "team-b-prod", false},
			{"get", "", "secrets", "team-b-prod", false},
			{"get", "", "secrets", "kube-system", false},
			{"list", "", "namespaces", "", false},
			{"create", "cloudcontrol.aws.hfl.dev", "cloudcontrolcontexts", "team-a-prod", false},
			{"create", "rbac.authorization.k8s.io", "rolebindings", "team-a-prod", false},
			// Nothing in the operator's namespace, where it runs.
			{"get", "", "secrets", sysNS, false},
			{"create", "", "pods", sysNS, false},
		} {
			if got := can(t, c, envManager, tc.verb, tc.group, tc.resource, tc.ns); got != tc.want {
				t.Errorf("can %s %s.%s in %q = %v, want %v", tc.verb, tc.resource, tc.group, tc.ns, got, tc.want)
			}
		}
	})

	t.Run("every kind when the context names none", func(t *testing.T) {
		cc := getCC(t)
		cc.Spec.Kinds = nil
		if err := c.Update(ctx, cc); err != nil {
			t.Fatal(err)
		}
		pass(t)
		var dep appsv1.Deployment
		if err := c.Get(ctx, types.NamespacedName{Namespace: sysNS, Name: envManager}, &dep); err != nil {
			t.Fatal(err)
		}
		for _, a := range dep.Spec.Template.Spec.Containers[0].Args {
			if strings.HasPrefix(a, "--cloudcontrol-kinds") {
				t.Errorf("kept %s", a)
			}
		}
		// The kinds that take over ACK's are served only where their CRDs
		// are installed, which the default install does not do (BND-509).
		var want []string
		for _, ty := range registry.Types {
			if ty.ReplacesACK == "" {
				want = append(want, ty.Ref())
			}
		}
		sort.Strings(want)
		if got := getCC(t).Status.Kinds; !slices.Equal(got, want) {
			t.Errorf("status.kinds has %d kinds, want the %d whose CRDs are installed", len(got), len(want))
		}
	})

	t.Run("ACK replacements get only the cluster-wide ACK owner lists", func(t *testing.T) {
		cc := getCC(t)
		cc.Spec.Kinds = []string{"VPC.ec2"}
		if err := c.Update(ctx, cc); err != nil {
			t.Fatal(err)
		}
		pass(t)
		const ackEC2 = "ec2.services.k8s.aws"
		for _, resource := range []string{"vpcs", "subnets", "securitygroups", "routetables", "natgateways"} {
			if !can(t, c, envManager, "list", ackEC2, resource, "") {
				t.Errorf("cannot list ACK %s across namespaces", resource)
			}
		}
		for _, tc := range []struct{ verb, group, resource string }{
			{"watch", ackEC2, "vpcs"},
			{"get", ackEC2, "vpcs"},
			{"patch", ackEC2, "vpcs"},
			{"list", ackEC2, "instances"},
			{"list", "", "secrets"},
			{"list", "ec2.cloudcontrol.aws.hfl.dev", "vpcs"},
		} {
			if can(t, c, envManager, tc.verb, tc.group, tc.resource, "") {
				t.Errorf("can %s %s.%s across namespaces", tc.verb, tc.resource, tc.group)
			}
		}

		cc = getCC(t)
		cc.Spec.Kinds = []string{"Detector.guardduty"}
		if err := c.Update(ctx, cc); err != nil {
			t.Fatal(err)
		}
		pass(t)
		var binding rbacv1.ClusterRoleBinding
		key := types.NamespacedName{Name: ackOwnerBindingName(cc.Namespace)}
		if err := c.Get(ctx, key, &binding); !apierrors.IsNotFound(err) {
			t.Errorf("ACK owner binding still exists after removing the replacement: %v", err)
		}

		// Give the context the binding again so the deletion test checks its cleanup.
		cc = getCC(t)
		cc.Spec.Kinds = []string{"VPC.ec2"}
		if err := c.Update(ctx, cc); err != nil {
			t.Fatal(err)
		}
		pass(t)
	})

	t.Run("the ACK side leaves the Cloud Control objects alone", func(t *testing.T) {
		ack := &Reconciler{Client: c, Options: Options{Images: map[string]string{"rds": "example.test/rds:dev"}, Identity: IdentityOwn}}
		if _, err := ack.Reconcile(ctx, allKey); err != nil {
			t.Fatal(err)
		}
		var dep appsv1.Deployment
		if err := c.Get(ctx, types.NamespacedName{Namespace: sysNS, Name: envManager}, &dep); err != nil {
			t.Fatalf("the ACK side's clean-up removed the Cloud Control manager: %v", err)
		}
	})

	t.Run("deleting the context removes the manager and its ServiceAccount", func(t *testing.T) {
		if err := c.Delete(ctx, getCC(t)); err != nil {
			t.Fatal(err)
		}
		pass(t)
		for _, o := range []client.Object{&appsv1.Deployment{}, &corev1.ServiceAccount{}} {
			if err := c.Get(ctx, types.NamespacedName{Namespace: sysNS, Name: envManager}, o); !apierrors.IsNotFound(err) {
				t.Errorf("%T still there after the context's deletion: %v", o, err)
			}
		}
		var binding rbacv1.ClusterRoleBinding
		if err := c.Get(ctx, types.NamespacedName{Name: ackOwnerBindingName(key.Namespace)}, &binding); !apierrors.IsNotFound(err) {
			t.Errorf("ACK owner binding still there after the context's deletion: %v", err)
		}
		var cc ccv1alpha1.CloudControlContext
		if err := c.Get(ctx, key, &cc); !apierrors.IsNotFound(err) {
			t.Errorf("the context is still there (finalizers %v): %v", cc.Finalizers, err)
		}
	})
}
