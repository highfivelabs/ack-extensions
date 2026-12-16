// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

//go:build live

// forward is the live mutation matrix's way to AWS (hack/live/matrix.sh):
// ACK's controllers on kind and the matrix's own SDK client sign with
// pkg/fakeaws's fake keys and send here, and each request is signed again
// with the run's federated credentials (cloudcontrol/test/live.Forwarder).
// No real credential enters the cluster. With --upstream it forwards to a
// fake on loopback instead, for a dry run. It runs until it is signalled,
// then prints how many requests of each action it forwarded.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/test/live"
	"github.com/highfivelabs/ack-extensions/pkg/fakeaws"
)

// motoAccount is moto's account; AWS Emulator's is 000000000000.
const motoAccount = "123456789012"

func main() {
	listen := flag.String("listen", "127.0.0.1:15000", "comma-separated addresses, loopback or private")
	upstream := flag.String("upstream", "", "dry run: forward to this fake on loopback, not to AWS")
	account := flag.String("fake-account", motoAccount, "dry run: the account the fake answers as (moto 123456789012, AWS Emulator 000000000000)")
	flag.Parse()
	if err := run(context.Background(), strings.Split(*listen, ","), *upstream, *account); err != nil {
		fmt.Fprintln(os.Stderr, "forward:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addrs []string, upstream, fakeAccount string) error {
	var f *live.Forwarder
	if upstream != "" {
		cfg, err := fakeaws.Config(upstream, live.Region())
		if err != nil {
			return err
		}
		if f, err = live.NewDryForwarder(cfg, fakeAccount, upstream); err != nil {
			return err
		}
	} else {
		r, err := live.Check(ctx, ".")
		if err != nil {
			return err
		}
		f = live.NewForwarder(r)
	}
	srv := &http.Server{Handler: f.Handler(), ReadHeaderTimeout: 30 * time.Second}
	failed := make(chan error, len(addrs))
	for _, a := range addrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			return err
		}
		// Never a public address: whoever reaches this acts as the run.
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() && !ip.IsPrivate() {
			return fmt.Errorf("listen address %q is not a loopback or private IP", a)
		}
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", a)
		if err != nil {
			return err
		}
		go func() { failed <- srv.Serve(l) }()
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-stop:
	case err := <-failed:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	_ = srv.Close()
	calls := f.Calls()
	keys := make([]string, 0, len(calls))
	for k := range calls {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%6d %s\n", calls[k], k)
	}
	return nil
}
