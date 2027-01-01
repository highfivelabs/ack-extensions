// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package e2e runs the generic Cloud Control manager the way it runs in a
// cluster: envtest's real kube-apiserver with the generated CRDs and ACK's
// core CRDs; the manager's real binary started as the operator starts it
// for a CloudControlContext (pkg/operator: the arguments, watching only the
// environment's namespace), authenticated as the environment's
// ServiceAccount and holding only the rights the operator's RoleBinding
// gives it; and the fake Cloud Control (cloudcontrol/test/fake) doing the
// work in moto. Nothing here may reach AWS (fake/guard.go says how that is
// enforced).
package e2e

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	ccv1alpha1 "github.com/highfivelabs/ack-extensions/cloudcontrol/apis/v1alpha1"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/test/fake"
	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/operator"
	"github.com/highfivelabs/ack-extensions/pkg/test/awsemulator"
)

// region is where the tests run: us-west-2 on the fakes; a live run's
// region on a live run (live_test.go).
var region = "us-west-2"

// motoAccount is the account moto answers as.
const motoAccount = "123456789012"

// envNS is the environment the manager serves; otherNS is a namespace it
// must leave alone.
const (
	envNS   = "team-a"
	otherNS = "team-b"
)

// callLog is what the tests read of Cloud Control: the fake, or on a live
// run the recorder in front of real Cloud Control (live_test.go).
type callLog interface {
	Calls() []fake.Call
	WriteOnly(typeName, identifier string) map[string]any
}

type env struct {
	c     client.Client
	cc    callLog
	ccURL string
	// moto is the SDK configuration the tests check the services with:
	// moto's, or on a live run the real account's.
	moto    aws.Config
	account string
	live    bool
	// emulator is set when ACK_TEST_BACKEND=aws-emulator: the manager's
	// Cloud Control and the tests' service clients are AWS Emulator's, not
	// the fake's over moto (docs/aws-emulator.md).
	emulator *awsemulator.Emulator
	logs     *syncBuffer
	ctx      context.Context
	schema   *runtime.Scheme
	// What runManager needs to start another manager.
	te       *envtest.Environment
	endpoint fakeaws.Endpoint
	root     string
	managers int
	// allKinds: the manager runs with no --cloudcontrol-kinds (startOptions.crds).
	allKinds bool
	// kinds: the manager runs only these (start); none is every kind.
	kinds []*registry.Type
}

// Target is where the end-to-end tests run, CLOUDCONTROL_E2E_TARGET:
// "fake" (the default, and what task check sets) or "real", which only a
// binary built with -tags live (task test-live, docs/live-runs.md) can
// start; built without it, startReal is nil and "real" fails.
func target(t *testing.T) string {
	switch v := os.Getenv("CLOUDCONTROL_E2E_TARGET"); v {
	case "", "fake":
		return "fake"
	case "real":
		if startReal == nil {
			t.Fatal("CLOUDCONTROL_E2E_TARGET=real: this test binary was built without -tags live; run task test-live (docs/live-runs.md)")
		}
		return "real"
	default:
		t.Fatalf("CLOUDCONTROL_E2E_TARGET=%q: fake or real", v)
		return ""
	}
}

// liveRun is what a live run's starter gives the harness: the recorder in
// front of real Cloud Control (a loopback URL, so the manager still runs
// under pkg/fakeaws), the real account's SDK configuration for the tests'
// own checks, and the manager's extra flags (the run's tag).
type liveRun struct {
	cc        callLog
	url       string
	cfg       aws.Config
	account   string
	extraArgs []string
}

// startReal is set by live_test.go, compiled only with -tags live.
var startReal func(t *testing.T) liveRun

func repoRoot(t *testing.T) string {
	wd, _ := os.Getwd()
	for dir := wd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			t.Fatalf("no go.mod above %s", wd)
		}
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func startMoto(t *testing.T, root string) string {
	if u := os.Getenv("MOTO_URL"); u != "" {
		return u
	}
	server := filepath.Join(root, ".cache", "moto-venv", "bin", "moto_server")
	if _, err := os.Stat(server); err != nil {
		t.Fatalf("%s is missing; run hack/moto.sh (or set MOTO_URL)", server)
	}
	port := freePort(t)
	var out syncBuffer
	cmd := exec.Command(server, "-H", "127.0.0.1", "-p", fmt.Sprint(port))
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Env = fakeaws.Isolated("PATH=" + os.Getenv("PATH"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	hc := fake.HTTPClient()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if resp, err := hc.Get(url + "/moto-api/"); err == nil {
			resp.Body.Close()
			return url
		}
	}
	t.Fatalf("moto did not start on %s:\n%s", url, out.String())
	return ""
}

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

func buildManager(t *testing.T, root string) string {
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "cloudcontrol-manager")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "manager")
		cmd := exec.Command("go", "build", "-o", binPath, "./cloudcontrol/cmd/manager")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binPath
}

func writeKubeconfig(t *testing.T, cfg *rest.Config) string {
	kc := clientcmdapi.NewConfig()
	kc.Clusters["envtest"] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
	kc.AuthInfos["envtest"] = &clientcmdapi.AuthInfo{ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData, Token: cfg.BearerToken}
	kc.Contexts["envtest"] = &clientcmdapi.Context{Cluster: "envtest", AuthInfo: "envtest"}
	kc.CurrentContext = "envtest"
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*kc, path); err != nil {
		t.Fatal(err)
	}
	return path
}

func moduleDir(t *testing.T, root, module string) string {
	// go list names no directory for a module that is not in the cache yet, and
	// reports no error.
	download := exec.CommandContext(t.Context(), "go", "mod", "download", module)
	download.Dir = root
	if out, err := download.CombinedOutput(); err != nil {
		t.Fatalf("go mod download %s: %v\n%s", module, err, out)
	}
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", module)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -m %s: %v", module, err)
	}
	return strings.TrimSpace(string(out))
}

// startFake brings up moto and the fake Cloud Control over it: the fake's
// URL is the manager's one endpoint.
func startFake(t *testing.T, root string) (*fake.Server, string, aws.Config) {
	t.Helper()
	motoURL := startMoto(t, root)
	if err := fake.LocalOnly(motoURL); err != nil {
		t.Fatal(err)
	}
	motoCfg, err := fake.AWSConfig(motoURL, region)
	if err != nil {
		t.Fatal(err)
	}

	cc := fake.New()
	for _, ty := range registry.Types {
		var b fake.Backend
		switch ty.TypeName {
		case "AWS::EC2::VPC":
			b = fake.NewVPC(motoCfg)
		case "AWS::EC2::Subnet":
			b = fake.NewSubnet(motoCfg)
		case "AWS::EC2::SecurityGroup":
			b = fake.NewSecurityGroup(motoCfg)
		case "AWS::EC2::RouteTable":
			b = fake.NewRouteTable(motoCfg)
		case "AWS::EC2::NatGateway":
			b = fake.NewNatGateway(motoCfg)
		case "AWS::IAM::SAMLProvider":
			b = fake.NewSAMLProvider(motoCfg)
		case "AWS::EC2::TransitGatewayRouteTable":
			b = fake.NewTransitGatewayRouteTable(motoCfg)
		case "AWS::GuardDuty::Detector":
			b = fake.NewDetector(motoCfg)
		case "AWS::GuardDuty::Filter":
			b = fake.NewFilter(motoCfg)
		case "AWS::SecurityHub::Hub":
			b = fake.NewHub(motoCfg)
		case "AWS::SecurityHub::OrganizationConfiguration":
			b = fake.NewOrganizationConfiguration(motoCfg, motoAccount, region)
		case "AWS::SecretsManager::ResourcePolicy":
			b = fake.NewSecretPolicy(motoCfg)
		case "AWS::SSO::PermissionSet":
			b = fake.NewPermissionSet(motoCfg)
		case "AWS::SSO::Assignment":
			b = fake.NewAssignment(motoCfg)
		case "AWS::EC2::TransitGatewayRoute":
			b = fake.NewTransitGatewayRoute(motoCfg)
		case "AWS::EC2::TransitGatewayRouteTableAssociation":
			b = fake.NewTransitGatewayRouteTableAssociation(motoCfg)
		case "AWS::EC2::TransitGatewayRouteTablePropagation":
			b = fake.NewTransitGatewayRouteTablePropagation(motoCfg)
		case "AWS::EC2::TransitGatewayPeeringAttachment":
			b = fake.NewTransitGatewayPeeringAttachment(motoCfg)
		case "AWS::ControlTower::LandingZone":
			// No emulator has Control Tower: a test double of ours.
			b = fake.NewLandingZone(motoAccount, region)
		case "AWS::Route53::QueryLoggingConfig":
			b = fake.NewQueryLoggingConfig(motoCfg)
		case "AWS::Route53Resolver::ResolverDNSSECConfig":
			b = fake.NewResolverDNSSECConfig(motoCfg)
		case "AWS::Config::ConfigurationRecorder":
			b = fake.NewConfigurationRecorder(motoCfg)
		case "AWS::Config::DeliveryChannel":
			b = fake.NewDeliveryChannel(motoCfg)
		case "AWS::Config::ConfigRule":
			b = fake.NewConfigRule(motoCfg)
		case "AWS::Config::ConfigurationAggregator":
			b = fake.NewConfigurationAggregator(motoCfg)
		case "AWS::Config::AggregationAuthorization":
			b = fake.NewAggregationAuthorization(motoCfg)
		case "AWS::Config::OrganizationConformancePack":
			b = fake.NewOrganizationConformancePack(motoCfg)
		case "AWS::ECR::RegistryPolicy":
			b = fake.NewRegistryPolicy(motoCfg)
		case "AWS::ECR::RegistryScanningConfiguration":
			b = fake.NewRegistryScanningConfiguration(motoCfg)
		case "AWS::IdentityStore::Group":
			b = fake.NewIdentityStoreGroup(motoCfg)
		case "AWS::IdentityStore::GroupMembership":
			b = fake.NewIdentityStoreGroupMembership(motoCfg)
		case "AWS::EC2::NetworkInterface":
			b = fake.NewNetworkInterface(motoCfg)
		case "AWS::EC2::EIPAssociation":
			b = fake.NewEIPAssociation(motoCfg)
		case "AWS::EC2::SecurityGroupIngress":
			b = fake.NewSecurityGroupIngress(motoCfg)
		case "AWS::EC2::SecurityGroupEgress":
			b = fake.NewSecurityGroupEgress(motoCfg)
		case "AWS::IdentityStore::User":
			b = fake.NewIdentityStoreUser(motoCfg)
		case "AWS::IAM::ServerCertificate":
			b = fake.NewServerCertificate(motoCfg)
		case "AWS::Route53::DelegationSet":
			b = fake.NewDelegationSet(motoCfg)
		case "AWS::Macie::Session":
			b = fake.NewMacieSession(motoCfg, motoAccount)
		case "AWS::InspectorV2::Filter":
			b = fake.NewInspectorFilter(motoCfg)
		default:
			if ty.Unproven != "" {
				// Marked in types.yaml: moto lacks the API, so the type
				// runs on the schema fake (TestEveryKindOnSchemaFake).
				b = fake.NewSchemaStore(ty.Schema(), motoAccount, region)
				break
			}
			t.Fatalf("no fake backend for %s (or mark it unproven in cloudcontrol/types.yaml)", ty.TypeName)
		}
		cc.Register(ty.Schema(), b)
	}
	// The fake passes everything that is not Cloud Control (STS) to moto,
	// so its URL is the manager's one endpoint.
	if err := cc.Upstream(motoURL); err != nil {
		t.Fatal(err)
	}
	ccURL := cc.Start()
	t.Cleanup(cc.Close)

	return cc, ccURL, motoCfg
}

// start brings up moto, the fake Cloud Control over it, envtest and the
// manager. It refuses to start unless both endpoints are local.
//
// kinds are the kinds the test creates, as a context names them
// (SAMLProvider.iam): the manager runs only their reconcilers, as the
// operator starts it for a context that lists them. Every kind's
// reconciler in one manager (1,350) is minutes of informer start-up per
// test, past the sync waits on a shared CI VM (HFL-751). A test that
// creates a kind it did not ask for fails at the create (kindGuard). No
// kinds: every kind in the registry, for the tests that sweep them all.
func start(t *testing.T, kinds ...string) *env {
	t.Helper()
	return startWithOptions(t, startOptions{kinds: kinds})
}

// startWith is start, the manager given extra arguments and environment
// (a later flag wins).
func startWith(t *testing.T, extraManagerArgs, extraManagerEnv []string, kinds ...string) *env {
	t.Helper()
	return startWithOptions(t, startOptions{managerArgs: extraManagerArgs, managerEnv: extraManagerEnv, kinds: kinds})
}

// startOptions shape the cluster and the manager start brings up.
type startOptions struct {
	managerArgs, managerEnv []string
	// crds, when set, are the only Cloud Control CRDs installed (file
	// names under cloudcontrol/config/crds), and the manager is started as
	// the operator starts it for a context that names no kinds: no
	// --cloudcontrol-kinds, every kind in the registry asked for. That is
	// a cluster that installs only the CRDs it uses, as the catalog's
	// fake-AWS run does (docs/cloudcontrol.md section 11, RECCC).
	crds []string
	// kinds, when set, are the only kinds the manager runs (start).
	kinds []string
}

func startWithOptions(t *testing.T, o startOptions) *env {
	t.Helper()
	extraManagerArgs, extraManagerEnv := o.managerArgs, o.managerEnv
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run through task cloudcontrol:test")
	}
	root := repoRoot(t)
	var (
		cc        callLog
		ccURL     string
		motoCfg   aws.Config
		account   = motoAccount
		extraArgs []string
		emu       *awsemulator.Emulator
	)
	live := target(t) == "real"
	if live {
		r := startReal(t)
		cc, ccURL, motoCfg, account, extraArgs = r.cc, r.url, r.cfg, r.account, r.extraArgs
	} else if awsemulator.Selected(t) {
		emu = awsemulator.Start(t)
		t.Logf("aws-emulator healthy in %s at %s", emu.Started.Round(time.Millisecond), emu.Endpoint)
		cfg, err := fake.AWSConfig(emu.URL, region)
		if err != nil {
			t.Fatal(err)
		}
		cc, ccURL, motoCfg, account = emu, emu.URL, cfg, awsemulator.Account
	} else {
		cc, ccURL, motoCfg = startFake(t, root)
	}
	endpoint, err := fakeaws.Parse(ccURL, fakeaws.Loopback)
	if err != nil {
		t.Fatal(err)
	}

	var kinds []*registry.Type
	for _, k := range o.kinds {
		ty := registry.ByRef(k)
		if ty == nil {
			t.Fatalf("start: no kind %q in the registry", k)
		}
		kinds = append(kinds, ty)
	}
	cfgDir := filepath.Join(root, "cloudcontrol", "config")
	crdDir := filepath.Join(cfgDir, "crds")
	files, _ := filepath.Glob(filepath.Join(crdDir, "*_*.yaml"))
	replacing, _ := filepath.Glob(filepath.Join(cfgDir, "crds-replacing-ack", "*_*.yaml"))
	files = append(files, replacing...)
	if len(kinds) > 0 {
		// Only the CRDs of the test's kinds and of the Cloud Control kinds
		// their references name: installing all 1,351 is most of a test's
		// start-up.
		files = nil
		seen := map[string]bool{}
		add := func(ty *registry.Type) {
			f := filepath.Join(cfgDir, ty.CRDFile())
			if !seen[f] {
				seen[f] = true
				files = append(files, f)
			}
		}
		for _, ty := range kinds {
			add(ty)
			for _, r := range ty.References {
				for _, ref := range registry.Types {
					if ref.Group == r.Group && ref.Kind == r.Kind {
						add(ref)
					}
				}
			}
		}
	}
	if o.crds != nil {
		files = nil
		for _, f := range o.crds {
			files = append(files, filepath.Join(crdDir, f))
		}
	}
	paths := append(files, filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/runtime"), "config", "crd", "bases"))
	te := &envtest.Environment{CRDDirectoryPaths: paths, ErrorIfCRDPathMissing: true}
	cfg, err := te.Start()
	if err != nil {
		t.Fatalf("envtest: %v", err)
	}
	t.Cleanup(func() { _ = te.Stop() })
	sch := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(sch)
	c, err := client.New(cfg, client.Options{Scheme: sch})
	if err != nil {
		t.Fatal(err)
	}

	// The environment, as the operator makes it for a CloudControlContext:
	// the ServiceAccount and the RoleBinding to the generated ClusterRole.
	ctx := context.Background()
	for _, n := range []string{envNS, otherNS} {
		if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"role.yaml", "ack-owners-role.yaml"} {
		roleYAML, err := os.ReadFile(filepath.Join(cfgDir, "rbac", name))
		if err != nil {
			t.Fatal(err)
		}
		var role rbacv1.ClusterRole
		if err := yaml.Unmarshal(roleYAML, &role); err != nil {
			t.Fatal(err)
		}
		if err := c.Create(ctx, &role); err != nil {
			t.Fatal(err)
		}
	}
	e := &env{c: c, cc: cc, ccURL: ccURL, moto: motoCfg, account: account, live: live, emulator: emu, ctx: context.Background(), schema: sch,
		te: te, endpoint: endpoint, root: root}
	e.allKinds = o.crds != nil
	e.kinds = kinds
	if len(e.kinds) > 0 {
		e.c = kindGuard(t, c, e.kinds)
	}
	e.logs = e.runManager(t, envNS, append(extraArgs, extraManagerArgs...), extraManagerEnv)
	return e
}

// runManager starts the manager for one environment, as the operator
// starts it for the namespace's CloudControlContext: the generated RBAC
// bindings, the manager's arguments, and the identity of
// the environment's ServiceAccount. A second call runs a second manager
// for another namespace (two version slots, docs/slot-moves.md).
func (e *env) runManager(t *testing.T, ns string, extraArgs, extraEnv []string) *syncBuffer {
	t.Helper()
	ctx := context.Background()
	cctx := &ccv1alpha1.CloudControlContext{
		ObjectMeta: metav1.ObjectMeta{Name: ccv1alpha1.ContextName, Namespace: ns, UID: types.UID(fmt.Sprintf("00000000-0000-0000-0000-%012d", e.managers+1))},
		Spec:       ccv1alpha1.CloudControlContextSpec{RoleARN: "arn:aws:iam::" + e.account + ":role/" + ns, Region: region},
	}
	e.managers++
	var kinds []string
	if !e.allKinds {
		types := e.kinds
		if len(types) == 0 {
			types = registry.Types
		}
		for _, ty := range types {
			kinds = append(kinds, ty.Ref())
		}
	}
	op := &operator.ContextReconciler{Image: "unused"}
	var managerArgs []string
	for _, o := range op.PlanContext(cctx, kinds) {
		switch o := o.(type) {
		case *rbacv1.RoleBinding:
			o.OwnerReferences = nil
			if err := e.c.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		case *rbacv1.ClusterRoleBinding:
			if err := e.c.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		case *appsv1.Deployment:
			managerArgs = o.Spec.Template.Spec.Containers[0].Args
		}
	}
	// The manager authenticates as the environment's ServiceAccount in the
	// operator's namespace would.
	sys := ccv1alpha1.DefaultSystemNamespace
	user, err := e.te.AddUser(envtest.User{
		Name:   "system:serviceaccount:" + sys + ":" + ccv1alpha1.ManagerName(ns),
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + sys, "system:authenticated"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	bin := buildManager(t, e.root)
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(ctx)
	// The operator's arguments, then the test's: local ports (a later flag
	// wins); fakeaws.Command adds the one endpoint's flags and environment
	// and refuses to start anything that could reach real AWS.
	args := append(append([]string{}, managerArgs...),
		"--log-level", "debug",
		"--enable-development-logging",
		"--deletion-policy", "delete",
		"--reconcile-default-resync-seconds", "5",
		"--metrics-addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		"--healthz-addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)),
	)
	args = append(args, extraArgs...)
	cmd, err := fakeaws.Command(ctx, e.endpoint, bin, args,
		append([]string{
			"KUBECONFIG=" + writeKubeconfig(t, user.Config()),
			"HOME=" + t.TempDir(),
			"PATH=" + os.Getenv("PATH"),
			"ACK_SYSTEM_NAMESPACE=" + ns,
		}, extraEnv...)...,
	)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("manager (%s) output:\n%s", ns, tail(logs.String(), maxDumpBytes))
			if ns == envNS {
				calls := e.cc.Calls()
				if n := len(calls) - maxDumpCalls; n > 0 {
					t.Logf("cloud control calls: the first %d are left out", n)
					calls = calls[n:]
				}
				for _, c := range calls {
					t.Logf("cloud control call: %s %s %s %s", c.Action, c.TypeName, c.Identifier, c.Body)
				}
			}
		}
	})
	return logs
}

// What a failed test prints of the manager's log and of the calls, from the
// end: the whole of a sweep's is gigabytes, more than the machine holds.
const (
	maxDumpBytes = 4 << 20
	maxDumpCalls = 2000
)

// tail is the last max bytes of s.
func tail(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return "(the start is left out)\n" + s[len(s)-max:]
}

// kindGuard fails a create of a Cloud Control kind the manager was not
// started with: without it the test would wait out its sync timeout on an
// object nothing reconciles.
func kindGuard(t *testing.T, c client.Client, kinds []*registry.Type) client.Client {
	g := guardedClient{Client: c, t: t, served: map[schema.GroupKind]bool{}}
	for _, ty := range kinds {
		g.served[ty.GVK().GroupKind()] = true
	}
	return g
}

type guardedClient struct {
	client.Client
	t      *testing.T
	served map[schema.GroupKind]bool
}

func (g guardedClient) Create(ctx context.Context, o client.Object, opts ...client.CreateOption) error {
	gk := o.GetObjectKind().GroupVersionKind().GroupKind()
	if strings.HasSuffix(gk.Group, "."+registry.GroupSuffix) && !g.served[gk] {
		g.t.Fatalf("create %s/%s %s: the manager was not started with that kind; add it to the test's start", gk.Group, gk.Kind, o.GetName())
	}
	return g.Client.Create(ctx, o, opts...)
}

// ---- object helpers ----

func gvk(kind string) schema.GroupVersionKind {
	for _, t := range registry.Types {
		if t.Kind == kind {
			return t.GVK()
		}
	}
	panic("no kind " + kind)
}

func obj(kind, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	u.SetGroupVersionKind(gvk(kind))
	u.SetNamespace(envNS)
	u.SetName(name)
	return u
}

func (e *env) get(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	out := &unstructured.Unstructured{}
	out.SetGroupVersionKind(u.GroupVersionKind())
	if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(u), out); err != nil {
		t.Fatalf("get %s: %v", u.GetName(), err)
	}
	return out
}

func eventually(t *testing.T, timeout time.Duration, what string, f func() error) {
	t.Helper()
	var last error
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if last = f(); last == nil {
			return
		}
	}
	t.Fatalf("%s: not within %s: %v", what, timeout, last)
}

func condition(u *unstructured.Unstructured, typ ackv1alpha1.ConditionType) (string, string) {
	cs, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range cs {
		m, _ := c.(map[string]any)
		if m["type"] == string(typ) {
			s, _ := m["status"].(string)
			msg, _ := m["message"].(string)
			return s, msg
		}
	}
	return "", ""
}

func (e *env) waitSynced(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	var got *unstructured.Unstructured
	eventually(t, 90*time.Second, u.GetName()+" synced and ready", func() error {
		got = e.get(t, u)
		if s, msg := condition(got, ackv1alpha1.ConditionTypeTerminal); s == "True" {
			t.Fatalf("%s is terminal: %s", u.GetName(), msg)
		}
		s, msg := condition(got, ackv1alpha1.ConditionTypeResourceSynced)
		r, _ := condition(got, ackv1alpha1.ConditionTypeReady)
		if s != "True" || r != "True" {
			return fmt.Errorf("synced=%q ready=%q: %s", s, r, msg)
		}
		return nil
	})
	return got
}

// update reads the object, changes it and writes it, again on a conflict
// (the manager writes the same object).
func (e *env) update(t *testing.T, u *unstructured.Unstructured, change func(*unstructured.Unstructured)) error {
	t.Helper()
	var err error
	for i := 0; i < 20; i++ {
		cur := e.get(t, u)
		change(cur)
		if err = e.c.Update(e.ctx, cur); err == nil || !apierrors.IsConflict(err) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}

func (e *env) waitGone(t *testing.T, u *unstructured.Unstructured) {
	t.Helper()
	eventually(t, 90*time.Second, u.GetName()+" deleted", func() error {
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(u.GroupVersionKind())
		err := e.c.Get(e.ctx, client.ObjectKeyFromObject(u), cur)
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("still there (err %v)", err)
	})
}

func (e *env) calls(action, typeName string) []fake.Call {
	var out []fake.Call
	for _, c := range e.cc.Calls() {
		if c.Action == action && (typeName == "" || c.TypeName == typeName) {
			out = append(out, c)
		}
	}
	return out
}

func secret(name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: envNS}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}
