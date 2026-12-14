// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

const (
	fixture   = "canary-volume"
	probeTag  = "canary-revision"
	motoURL   = "http://moto.fake-aws.svc.cluster.local:5000"
	namespace = "ack-canary-system"
	target    = "ack-ec2"
)

type observation struct {
	id    string
	value string
}

type probe struct {
	interval time.Duration
	read     func(context.Context, string) (observation, error)
	patch    func(context.Context, string) error
}

func (p probe) check(ctx context.Context) error {
	var baseline observation
	err := wait.PollUntilContextCancel(ctx, p.interval, true, func(ctx context.Context) (bool, error) {
		var err error
		baseline, err = p.read(ctx, "")
		return baseline.id != "", err
	})
	if err != nil {
		return fmt.Errorf("read Volume fixture from moto: %w", err)
	}

	desired := rand.Text()
	if err := p.patch(ctx, desired); err != nil {
		return fmt.Errorf("patch Volume probe tag: %w", err)
	}

	var observed observation
	err = wait.PollUntilContextCancel(ctx, p.interval, true, func(ctx context.Context) (bool, error) {
		value, err := p.read(ctx, baseline.id)
		if err != nil {
			return false, err
		}
		observed = value
		return observed.id == baseline.id && observed.value == desired, nil
	})
	if err != nil {
		return fmt.Errorf("moto Volume %s tag: baseline=%q expected=%q observed=%q: %w",
			baseline.id, baseline.value, desired, observed.value, err)
	}
	log.Printf("moto Volume %s tag: baseline=%q expected=%q observed=%q",
		baseline.id, baseline.value, desired, observed.value)
	return nil
}

func readVolume(client *ec2.Client) func(context.Context, string) (observation, error) {
	return func(ctx context.Context, id string) (observation, error) {
		input := &ec2.DescribeVolumesInput{
			Filters: []ec2types.Filter{{Name: aws.String("tag:canary-fixture"), Values: []string{fixture}}},
		}
		if id != "" {
			input.VolumeIds = []string{id}
		}
		response, err := client.DescribeVolumes(ctx, input)
		if err != nil {
			return observation{}, err
		}
		if len(response.Volumes) > 1 || response.NextToken != nil {
			return observation{}, fmt.Errorf("multiple moto volumes match fixture %q", fixture)
		}
		if len(response.Volumes) == 0 {
			return observation{}, nil
		}
		volume := response.Volumes[0]
		for _, tag := range volume.Tags {
			if aws.ToString(tag.Key) == probeTag {
				return observation{id: aws.ToString(volume.VolumeId), value: aws.ToString(tag.Value)}, nil
			}
		}
		return observation{}, fmt.Errorf("moto Volume %s is missing tag %q", aws.ToString(volume.VolumeId), probeTag)
	}
}

func patchVolumeTag(ctx context.Context, volumes dynamic.ResourceInterface, desired string) error {
	volume, err := volumes.Get(ctx, fixture, metav1.GetOptions{})
	if err != nil {
		return err
	}
	tags, _, err := unstructured.NestedSlice(volume.Object, "spec", "tags")
	if err != nil {
		return err
	}
	for index, item := range tags {
		tag, ok := item.(map[string]any)
		if !ok || tag["key"] != probeTag {
			continue
		}
		// Test the identity and tag position without racing status writes.
		path := fmt.Sprintf("/spec/tags/%d", index)
		patch, err := json.Marshal([]map[string]any{
			{"op": "test", "path": "/metadata/uid", "value": volume.GetUID()},
			{"op": "test", "path": path, "value": tag},
			{"op": "replace", "path": path + "/value", "value": desired},
		})
		if err != nil {
			return err
		}
		_, err = volumes.Patch(ctx, fixture, types.JSONPatchType, patch, metav1.PatchOptions{})
		return err
	}
	return fmt.Errorf("Kubernetes Volume %q is missing tag %q", fixture, probeTag)
}

type result struct {
	success int
	when    int64
}

func newChecker(check func(context.Context) error, timeout time.Duration) http.Handler {
	var running sync.Mutex
	var last atomic.Pointer[result]
	mux := http.NewServeMux()
	mux.HandleFunc("POST /check", func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Name, Namespace, Checksum string }
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil ||
			payload.Name != target || payload.Namespace != namespace || payload.Checksum == "" {
			http.Error(w, "expected the ACK Flagger canary payload", http.StatusBadRequest)
			return
		}
		if !running.TryLock() {
			http.Error(w, "check already running", http.StatusServiceUnavailable)
			return
		}
		defer running.Unlock()

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		err := check(ctx)
		outcome := result{when: time.Now().Unix()}
		if err == nil {
			outcome.success = 1
		}
		last.Store(&outcome)
		if err != nil {
			log.Printf("checksum=%s check failed: %v", payload.Checksum, err)
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		log.Printf("checksum=%s check passed", payload.Checksum)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		if outcome := last.Load(); outcome != nil {
			fmt.Fprintf(w, "# HELP ack_canary_probe_success Whether the last canary check passed.\n"+
				"# TYPE ack_canary_probe_success gauge\n"+
				"ack_canary_probe_success{kind=\"Volume\"} %d\n"+
				"# HELP ack_canary_probe_timestamp_seconds Completion time of the last canary check.\n"+
				"# TYPE ack_canary_probe_timestamp_seconds gauge\n"+
				"ack_canary_probe_timestamp_seconds{kind=\"Volume\"} %d\n", outcome.success, outcome.when)
		}
	})
	return mux
}

// motoHTTP limits AWS SDK requests to the in-cluster moto Service.
type motoHTTP struct {
	endpoint *url.URL
	client   *http.Client
}

func (m motoHTTP) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != m.endpoint.Scheme || req.URL.Host != m.endpoint.Host {
		return nil, fmt.Errorf("checker AWS request outside moto endpoint: %s", req.URL.Host)
	}
	return m.client.Do(req)
}

func main() {
	config, err := rest.InClusterConfig()
	if err != nil {
		log.Fatal(err)
	}
	kube, err := dynamic.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}
	volumes := kube.Resource(schema.GroupVersionResource{
		Group: "ec2.aws.hfl.dev", Version: "v1alpha1", Resource: "volumes",
	}).Namespace("canary")
	moto := fakeaws.MustParse(motoURL, fakeaws.Cluster)
	awsConfig := moto.Config("us-west-2")
	endpoint, err := url.Parse(moto.String())
	if err != nil {
		log.Fatal(err)
	}
	awsConfig.HTTPClient = motoHTTP{endpoint, &http.Client{
		Transport: &http.Transport{},
		Timeout:   4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
	p := probe{
		interval: time.Second,
		read:     readVolume(ec2.NewFromConfig(awsConfig)),
		patch: func(ctx context.Context, desired string) error {
			return patchVolumeTag(ctx, volumes, desired)
		},
	}
	server := http.Server{
		Addr:              ":8080",
		Handler:           newChecker(p.check, 12*time.Second),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      15 * time.Second,
	}
	log.Fatal(server.ListenAndServe())
}
