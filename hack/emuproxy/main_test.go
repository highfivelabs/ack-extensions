// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAWSEscape(t *testing.T) {
	if got, want := awsEscape("a b/c~d"), "a%20b%2Fc~d"; got != want {
		t.Fatalf("awsEscape = %q, want %q", got, want)
	}
}

func TestReadCredentials(t *testing.T) {
	p := filepath.Join(t.TempDir(), "creds")
	if err := os.WriteFile(p, []byte("[default]\naws_access_key_id = AKID\naws_secret_access_key = SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, secret, err := readCredentials(p)
	if err != nil || id != "AKID" || secret != "SECRET" {
		t.Fatalf("readCredentials = %q, %q, %v", id, secret, err)
	}
	if err := os.WriteFile(p, []byte("[default]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readCredentials(p); err == nil {
		t.Fatal("no key pair: want an error")
	}
}

// A request for <bucket>.<base> goes to /<bucket>/ upstream, signed again
// with the emulator's key for the service and Region the caller named.
func TestProxyMovesBucketAndSigns(t *testing.T) {
	var got *http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, "ok")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	p := &proxy{up: u, akid: "EMUKEY", secret: "s", client: up.Client()}
	req := httptest.NewRequest("GET", "http://bkt."+*base+"/key?x=1", nil)
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=fake/20260101/us-west-2/s3/aws4_request, SignedHeaders=host, Signature=00")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != 200 || got == nil {
		t.Fatalf("status %d, upstream reached: %v", rec.Code, got != nil)
	}
	if got.URL.Path != "/bkt/key" {
		t.Errorf("upstream path = %q, want /bkt/key", got.URL.Path)
	}
	if a := got.Header.Get("Authorization"); !strings.Contains(a, "Credential=EMUKEY/") || !strings.Contains(a, "/us-west-2/s3/aws4_request") {
		t.Errorf("Authorization = %q: want the emulator's key for us-west-2 s3", a)
	}
}
