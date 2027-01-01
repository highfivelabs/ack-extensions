// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package harness runs one service's controller the way it runs in a
// cluster, against a fake AWS, for end-to-end tests:
//
//   - the fake AWS is moto in server mode (Apache-2.0, a Python package
//     pinned in hack/moto-requirements.txt and installed by hack/moto.sh);
//     MOTO_URL points at one already running instead;
//   - the Kubernetes API is envtest's real kube-apiserver and etcd, with
//     our CRDs, ACK's core CRDs (services.k8s.aws) and the CRDs of the ACK
//     controllers our kinds reference, all read from the Go modules at the
//     versions go.mod pins, and the copies in hack/ack-crds of ACK's CRDs
//     whose controllers are not modules here (UPSTREAM.md);
//   - the controller is the service's real binary
//     (services/<svc>/cmd/controller), or another main package a
//     Controller names (ACK's own controller, from its Go module), built
//     once and started with the
//     flags ACK's Helm chart passes, pointed at moto by one setting
//     (pkg/fakeaws): every endpoint it has, fake credentials and a dead
//     proxy, verified before it starts.
//
// Nothing here talks to real AWS: the process can reach only moto, and
// the test's own SDK clients dial loopback addresses only.
package harness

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

	"github.com/aws/aws-sdk-go-v2/aws"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	"github.com/highfivelabs/ack-extensions/pkg/test/awsemulator"
)

// Region is the AWS region every test uses: us-west-2 on the fakes, the
// live run's region on a live run (tests/e2e/live_test.go sets it).
var Region = "us-west-2"

// Env is a running test environment.
type Env struct {
	Client  client.Client
	MotoURL string
	AWS     aws.Config
	Rest    *rest.Config
	// Account is the account the backend answers as: moto's 123456789012,
	// or the emulator's 000000000000 (docs/aws-emulator.md).
	Account string
	logs    *syncBuffer
}

// Live starts a live run's forwarder (docs/live-runs.md): a loopback URL
// in moto's place that signs every request again with the run's
// federated credentials and sends it to the sandbox account. It is set
// only by tests/e2e/live_test.go, built with -tags live (task test-live
// SUITE=ack), never by task check; ACK_TEST_BACKEND=live without it fails.
// It returns the URL, the account and the managers' extra flags (the
// run's tag on everything they make).
var Live func(t *testing.T) (url, account string, args []string)

// LiveSlowdown is how much longer Eventually waits on a live run.
const LiveSlowdown = 5

// IsLive reports whether this is a live run (ACK_TEST_BACKEND=live).
func IsLive() bool { return os.Getenv("ACK_TEST_BACKEND") == "live" }

// MotoAccount is the account moto answers as.
const MotoAccount = "123456789012"

// RepoRoot is the repository root, found from this package's directory.
func RepoRoot(t testing.TB) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			t.Fatalf("no go.mod above %s", wd)
		}
	}
}

func moduleDir(t testing.TB, root, module string) string {
	t.Helper()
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

// Start brings up moto, envtest and the controller of one service
// ("applicationautoscaling", "autoscaling", "cloudtrail", "ec2", "ecr", "elbv2", "eventbridge", "iam", "kms", "lakeformation", "lambda", "organizations", "pinpoint", "rds", "redshift", "s3", "s3control", "scheduler", "wafv2"), and registers their teardown with t.Cleanup.
func Start(t *testing.T, service string, scheme *runtime.Scheme) *Env {
	t.Helper()
	env, _ := StartControllers(t, service, scheme, Controller{})
	return env
}

// Controller is one run of a service's controller: the arguments and
// environment it gets beyond the Helm chart's (a later flag wins).
type Controller struct {
	Args []string
	Env  []string
	// Main is the main package to build, a Go import path; empty is the
	// service's own manager (./services/<service>/cmd/controller). ACK's
	// controller of a module go.mod pins, such as
	// github.com/aws-controllers-k8s/kms-controller/cmd/controller, runs
	// ACK's side of a test of an extension of ACK's kinds.
	Main string
}

// Logs is a running controller's output.
type Logs struct{ b *syncBuffer }

// String is what the controller wrote so far.
func (l *Logs) String() string {
	l.b.mu.Lock()
	defer l.b.mu.Unlock()
	return l.b.b.String()
}

// StartControllers is Start with several runs of the service's controller
// against the one API server and fake AWS: two version slots, each
// watching its own namespace (docs/slot-moves.md). Env.Logs is the first's.
func StartControllers(t *testing.T, service string, scheme *runtime.Scheme, ctrls ...Controller) (*Env, []*Logs) {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run through task test")
	}
	root := RepoRoot(t)

	motoURL, account := os.Getenv("MOTO_URL"), MotoAccount
	var liveArgs []string
	if IsLive() {
		if Live == nil {
			t.Fatal("ACK_TEST_BACKEND=live, but the tests were built without -tags live (task test-live SUITE=ack)")
		}
		motoURL, account, liveArgs = Live(t)
	} else if awsemulator.Selected(t) {
		account = awsemulator.Account
		// ACK_TEST_BACKEND=aws-emulator: AWS Emulator in moto's place, behind
		// its loopback proxy (docs/aws-emulator.md).
		motoURL = awsemulator.Start(t).URL
	} else if motoURL == "" {
		motoURL = startMoto(t, root)
	}
	endpoint, err := fakeaws.Parse(motoURL, fakeaws.Loopback)
	if err != nil {
		t.Fatal(err)
	}

	crds := []string{
		filepath.Join(root, "config", "crds", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/runtime"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/ec2-controller"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/elbv2-controller"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/iam-controller"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/kms-controller"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/lambda-controller"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/organizations-controller"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/rds-controller"), "config", "crd", "bases"),
		filepath.Join(moduleDir(t, root, "github.com/aws-controllers-k8s/wafv2-controller"), "config", "crd", "bases"),
		filepath.Join(root, "hack", "ack-crds"),
	}
	te := &envtest.Environment{CRDDirectoryPaths: crds, ErrorIfCRDPathMissing: true}
	cfg, err := te.Start()
	if err != nil {
		t.Fatalf("envtest: %v", err)
	}
	t.Cleanup(func() { _ = te.Stop() })

	if scheme == nil {
		scheme = runtime.NewScheme()
	}
	_ = clientgoscheme.AddToScheme(scheme)
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	kubeconfig := writeKubeconfig(t, cfg)
	var all []*Logs
	for _, ctl := range ctrls {
		main := ctl.Main
		if main == "" {
			main = "./services/" + service + "/cmd/controller"
		}
		bin := buildController(t, root, main)
		ctl.Args = append(append([]string(nil), liveArgs...), ctl.Args...)
		all = append(all, &Logs{b: runController(t, bin, kubeconfig, endpoint, ctl)})
	}

	return &Env{Client: c, MotoURL: motoURL, AWS: endpoint.Config(Region), Rest: cfg, Account: account, logs: all[0].b}, all
}

// Logs is what the controller wrote so far.
func (e *Env) Logs() string {
	e.logs.mu.Lock()
	defer e.logs.mu.Unlock()
	return e.logs.b.String()
}

func freePort(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// Moto starts a moto of the test's own, for a test that needs the fake AWS
// but not envtest or a controller, and returns its URL. It is not
// MOTO_URL's: account-wide state (an IAM alias, a password policy, a
// region's default VPC) is the test's alone. A live run or the AWS
// Emulator skips the test.
func Moto(t *testing.T) string {
	t.Helper()
	if IsLive() || awsemulator.Selected(t) {
		t.Skip("moto only: ACK_TEST_BACKEND is " + os.Getenv("ACK_TEST_BACKEND"))
	}
	return startMoto(t, RepoRoot(t))
}

func startMoto(t *testing.T, root string) string {
	t.Helper()
	server := filepath.Join(root, ".cache", "moto-venv", "bin", "moto_server")
	if _, err := os.Stat(server); err != nil {
		t.Fatalf("%s is missing; run hack/moto.sh (or set MOTO_URL)", server)
	}
	port := freePort(t)
	var out bytes.Buffer
	cmd := exec.Command(server, "-H", "127.0.0.1", "-p", fmt.Sprint(port))
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Env = fakeaws.Isolated("PATH=" + os.Getenv("PATH"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(30 * time.Second)
	hc := fakeaws.HTTPClient()
	for time.Now().Before(deadline) {
		if resp, err := hc.Get(url + "/moto-api/"); err == nil {
			resp.Body.Close()
			return url
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("moto did not start on %s:\n%s", url, out.String())
	return ""
}

func writeKubeconfig(t *testing.T, cfg *rest.Config) string {
	t.Helper()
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

var (
	buildOnce sync.Map // main package -> *builtBinary
)

type builtBinary struct {
	once sync.Once
	path string
	err  error
}

func buildController(t *testing.T, root, main string) string {
	t.Helper()
	v, _ := buildOnce.LoadOrStore(main, &builtBinary{})
	b := v.(*builtBinary)
	b.once.Do(func() {
		dir, err := os.MkdirTemp("", "ack-ext-controller")
		if err != nil {
			b.err = err
			return
		}
		b.path = filepath.Join(dir, "controller")
		cmd := exec.Command("go", "build", "-o", b.path, main)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			b.err = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if b.err != nil {
		t.Fatal(b.err)
	}
	return b.path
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

// runController starts the binary with the arguments ACK's Helm chart
// gives a controller (templates/helm/templates/deployment.yaml), and an
// environment built from nothing: the kubeconfig, and what fakeaws.Command
// adds for the endpoint (every endpoint, fake credentials, the dead proxy).
func runController(t *testing.T, bin, kubeconfig string, endpoint fakeaws.Endpoint, ctl Controller) *syncBuffer {
	t.Helper()
	sb := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	cmd, err := fakeaws.Command(ctx, endpoint, bin, append([]string{
		"--aws-region", Region,
		"--log-level", "debug",
		"--enable-development-logging",
		"--deletion-policy", "delete",
		"--reconcile-default-resync-seconds", "5",
		"--metrics-addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		"--healthz-addr", fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		"--enable-carm=false",
	}, ctl.Args...),
		append([]string{
			"KUBECONFIG=" + kubeconfig,
			"HOME=" + t.TempDir(),
			"PATH=" + os.Getenv("PATH"),
			"ACK_SYSTEM_NAMESPACE=default",
		}, ctl.Env...)...,
	)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = sb, sb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			sb.mu.Lock()
			t.Logf("controller output:\n%s", sb.b.String())
			sb.mu.Unlock()
		}
	})
	return sb
}

// Eventually polls f until it returns nil or the timeout passes. On a live
// run the timeout is LiveSlowdown times longer: real AWS takes minutes
// where moto answers at once (a VPN gateway's detach, live run
// ackx-11160326-b656).
func Eventually(t *testing.T, timeout time.Duration, what string, f func() error) {
	t.Helper()
	if IsLive() {
		timeout *= LiveSlowdown
	}
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		if last = f(); last == nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s: not within %s: %v", what, timeout, last)
}
